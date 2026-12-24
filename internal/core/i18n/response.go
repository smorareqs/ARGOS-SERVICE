package i18n

import (
	"reflect"
	"sync"
)

// Las respuestas marcan con la etiqueta i18n los campos que escribe el
// servidor:
//
//	Message string `json:"message" i18n:"text"`  siempre lo escribe el servidor
//	Title   string `json:"title" i18n:"auto"`    a veces: solo lo de enAuto
//
// Value recorre la respuesta y los traduce. No cambia el valor original (puede
// ser un catalogo compartido): copia lo que lleva textos marcados.

const tag = "i18n"

// marked guarda por tipo si lleva algun campo marcado.
var marked sync.Map // reflect.Type → bool

func hasText(t reflect.Type) bool {
	if v, ok := marked.Load(t); ok {
		return v.(bool)
	}
	found := search(t, map[reflect.Type]bool{})
	marked.Store(t, found)
	return found
}

// search recorre el tipo; visiting corta los tipos que se contienen a si mismos.
func search(t reflect.Type, visiting map[reflect.Type]bool) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return search(t.Elem(), visiting)
	case reflect.Interface:
		return true // solo se sabe al ver el valor
	case reflect.Struct:
		if visiting[t] {
			return false
		}
		visiting[t] = true
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if f.Tag.Get(tag) != "" || search(f.Type, visiting) {
				return true
			}
		}
	}
	return false
}

// Value devuelve v con sus textos marcados en el idioma l.
func Value(l Lang, v any) any {
	if v == nil || dicts[l] == nil {
		return v
	}
	rv := reflect.ValueOf(v)
	if !hasText(rv.Type()) {
		return v
	}
	return translate(l, rv).Interface()
}

// translate devuelve v traducido. Un nil o un tipo sin textos vuelve tal cual.
func translate(l Lang, v reflect.Value) reflect.Value {
	if !hasText(v.Type()) {
		return v
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
		if v.IsNil() {
			return v
		}
	}
	out := reflect.New(v.Type()).Elem()
	switch v.Kind() {
	case reflect.Pointer:
		out.Set(reflect.New(v.Type().Elem()))
		out.Elem().Set(translate(l, v.Elem()))
	case reflect.Interface:
		out.Set(translate(l, v.Elem()))
	case reflect.Slice:
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		translateItems(l, out, v)
	case reflect.Array:
		translateItems(l, out, v)
	case reflect.Map:
		out.Set(reflect.MakeMapWithSize(v.Type(), v.Len()))
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), translate(l, it.Value()))
		}
	case reflect.Struct:
		out.Set(v)
		translateFields(l, out)
	default:
		return v
	}
	return out
}

func translateItems(l Lang, out, v reflect.Value) {
	for i := range v.Len() {
		out.Index(i).Set(translate(l, v.Index(i)))
	}
}

// translateFields traduce en su sitio los campos de out, que ya es una copia.
func translateFields(l Lang, out reflect.Value) {
	for i := range out.NumField() {
		f := out.Type().Field(i)
		if !f.IsExported() {
			continue
		}
		switch f.Tag.Get(tag) {
		case "":
			if hasText(f.Type) {
				out.Field(i).Set(translate(l, out.Field(i)))
			}
		case "auto":
			setText(out.Field(i), func(s string) string { return Auto(l, s) })
		default:
			setText(out.Field(i), func(s string) string { return Text(l, s) })
		}
	}
}

// setText traduce un campo string, *string, []string o map[string]any (sus
// valores de texto).
func setText(f reflect.Value, tr func(string) string) {
	switch f.Kind() {
	case reflect.String:
		f.SetString(tr(f.String()))
	case reflect.Pointer:
		if !f.IsNil() {
			p := reflect.New(f.Type().Elem())
			p.Elem().Set(f.Elem())
			setText(p.Elem(), tr)
			f.Set(p)
		}
	case reflect.Slice:
		if !f.IsNil() {
			list := reflect.MakeSlice(f.Type(), f.Len(), f.Len())
			reflect.Copy(list, f)
			for i := range list.Len() {
				setText(list.Index(i), tr)
			}
			f.Set(list)
		}
	case reflect.Map:
		if !f.IsNil() {
			data := reflect.MakeMapWithSize(f.Type(), f.Len())
			for it := f.MapRange(); it.Next(); {
				v := it.Value()
				if s, ok := v.Interface().(string); ok {
					v = reflect.ValueOf(tr(s))
				}
				data.SetMapIndex(it.Key(), v)
			}
			f.Set(data)
		}
	}
}
