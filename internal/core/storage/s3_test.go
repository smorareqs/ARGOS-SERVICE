package storage

import (
	"context"
	"net/url"
	"testing"
	"time"
)

func newTestS3(t *testing.T) *S3 {
	t.Helper()
	b, err := NewS3(context.Background(), S3Options{Region: "us-east-2", Bucket: "b", AccessKey: "a", SecretKey: "s"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func signedQuery(t *testing.T, b *S3, ttl time.Duration) url.Values {
	t.Helper()
	raw, err := b.PresignGet(context.Background(), "tenants/x/logo.png", ttl)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestLongDownloadsKeepTheSameURL(t *testing.T) {
	q := signedQuery(t, newTestS3(t), LogoTTL)
	at, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	if !at.Equal(at.Truncate(LogoTTL / 2)) {
		t.Errorf("la hora de firma no esta redondeada: %s", at)
	}
	if left := time.Until(at.Add(LogoTTL)); left < LogoTTL/2-time.Minute || left > LogoTTL {
		t.Errorf("vigencia fuera de rango: %s", left)
	}
	if got := q.Get("response-cache-control"); got != "private, max-age=43200, immutable" {
		t.Errorf("Cache-Control inesperado: %q", got)
	}
}

func TestShortDownloadsAreSignedNowAndNotCached(t *testing.T) {
	q := signedQuery(t, newTestS3(t), DownloadTTL)
	at, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	if age := time.Since(at); age > time.Minute || q.Has("response-cache-control") {
		t.Errorf("un documento se firma al momento y sin cache: %s, %q", age, q.Get("response-cache-control"))
	}
}
