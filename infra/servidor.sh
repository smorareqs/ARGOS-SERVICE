#!/bin/bash
# Prepara el servidor de ARGOS y pone en marcha la version indicada. Corre en la
# instancia, como root, desde infra/desplegar.sh (Session Manager). Se puede
# repetir: solo cambia lo que falta.
#   servidor.sh <version> <url publica>
set -euo pipefail
VERSION=$1 WEB_URL=$2
REGION=us-east-2 ACCOUNT=$(aws sts get-caller-identity --query Account --output text)
OPS=argos-operacion-$ACCOUNT PGDATA=/var/lib/pgsql/data
umask 027

param() { jq -er --arg n "/argos/prod/$1" '.Parameters[] | select(.Name == $n) | .Value' <<<"$PARAMS"; }

# --- Paquetes, zona horaria y swap (1 GB de RAM) ---
dnf install -y -q postgresql16-server postgresql16-contrib jq openssl tzdata >/dev/null
if [ ! -f /swapfile ]; then
  dd if=/dev/zero of=/swapfile bs=1M count=1024 status=none
  chmod 600 /swapfile && mkswap /swapfile >/dev/null && swapon /swapfile
  echo '/swapfile none swap sw 0 0' >> /etc/fstab
fi
PARAMS=$(aws ssm get-parameters-by-path --region $REGION --path /argos/prod --with-decryption --output json)

# --- PostgreSQL en su propio disco ---
if ! mountpoint -q /var/lib/pgsql; then
  DISK=$(readlink -f /dev/sdf)
  blkid "$DISK" >/dev/null || mkfs.xfs -q -L argosdb "$DISK"
  grep -q argosdb /etc/fstab || echo 'LABEL=argosdb /var/lib/pgsql xfs defaults,nofail 0 2' >> /etc/fstab
  systemctl daemon-reload && mount /var/lib/pgsql
  chown postgres:postgres /var/lib/pgsql && chmod 700 /var/lib/pgsql && restorecon -R /var/lib/pgsql || true
fi
[ -f $PGDATA/PG_VERSION ] || PGSETUP_INITDB_OPTIONS="--data-checksums --encoding=UTF8 --locale=C.UTF-8" postgresql-setup --initdb >/dev/null
if [ ! -f $PGDATA/server.key ]; then
  openssl req -new -x509 -days 3650 -nodes -subj "/CN=argos-db" -keyout $PGDATA/server.key -out $PGDATA/server.crt 2>/dev/null
  chown postgres:postgres $PGDATA/server.{key,crt} && chmod 600 $PGDATA/server.key
fi
cat > $PGDATA/argos.conf <<CONF
listen_addresses = '*'
ssl = on
password_encryption = 'scram-sha-256'
max_connections = 40
shared_buffers = 128MB
effective_cache_size = 384MB
work_mem = 4MB
maintenance_work_mem = 48MB
log_connections = on
idle_in_transaction_session_timeout = '10min'
CONF
grep -q "argos.conf" $PGDATA/postgresql.conf || echo "include = 'argos.conf'" >> $PGDATA/postgresql.conf
cat > $PGDATA/pg_hba.conf <<CONF
# La aplicacion entra por la red local de la maquina; las personas, solo con TLS
# (el grupo de seguridad ademas limita la IP). Nadie mas.
local   all     postgres                    peer
host    argos   argos       127.0.0.1/32    scram-sha-256
hostssl argos   +personas   0.0.0.0/0       scram-sha-256
CONF
chown postgres:postgres $PGDATA/argos.conf $PGDATA/pg_hba.conf
systemctl enable -q postgresql
systemctl restart postgresql

# Las claves viajan por la entrada de psql, no por la linea de comandos.
DB_PASSWORD=$(param db-app-password) PERSON=$(param db-persona-usuario) PERSON_PASSWORD=$(param db-persona-password)
cd /tmp
sudo -u postgres psql -qX -v ON_ERROR_STOP=1 <<SQL
SET log_statement = 'none';
SELECT 'CREATE ROLE argos LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'argos') \gexec
SELECT 'CREATE ROLE personas NOLOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'personas') \gexec
SELECT 'CREATE ROLE "$PERSON" LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '$PERSON') \gexec
SELECT 'CREATE DATABASE argos OWNER argos' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'argos') \gexec
ALTER ROLE argos PASSWORD '$DB_PASSWORD';
ALTER ROLE "$PERSON" PASSWORD '$PERSON_PASSWORD' CONNECTION LIMIT 10;
GRANT personas, pg_read_all_data, pg_write_all_data TO "$PERSON";
REVOKE CONNECT, TEMPORARY ON DATABASE argos FROM PUBLIC;
GRANT CONNECT, TEMPORARY ON DATABASE argos TO "$PERSON";
SQL

# --- Configuracion y binario ---
id argos &>/dev/null || useradd --system --no-create-home --shell /sbin/nologin argos
install -d -o root -g argos -m 750 /etc/argos
install -d -m 755 /opt/argos
cat > /etc/argos/argos.env <<ENV
ARGOS_ENVIRONMENT=production
ARGOS_TRUST_PROXY=true
ARGOS_POSTGRES_HOST=127.0.0.1
ARGOS_POSTGRES_USER=argos
ARGOS_POSTGRES_PASSWORD=$DB_PASSWORD
ARGOS_POSTGRES_DB=argos
ARGOS_DB_MAX_CONNS=12
ARGOS_WORKER_CONCURRENCY=2
ARGOS_SECRET_KEY=$(param secret-key)
ARGOS_FIELD_ENCRYPTION_KEY=$(param field-encryption-key)
ARGOS_CORS_ORIGINS=$WEB_URL
ARGOS_WEB_BASE_URL=$WEB_URL
ARGOS_AWS_REGION=$REGION
ARGOS_S3_BUCKET=argos-archivos-$ACCOUNT
ARGOS_MAIL_DRIVER=ses
ARGOS_SES_FROM="ARGOS <$(param correo-remitente)>"
ENV
# Opcionales: clave del mapa y de los avisos push, cuando existan.
if V=$(param google-maps-key 2>/dev/null); then echo "ARGOS_GOOGLE_MAPS_KEY=$V" >> /etc/argos/argos.env; fi
if V=$(param fcm-credentials 2>/dev/null); then
  printf '%s' "$V" > /etc/argos/fcm.json && echo "ARGOS_FCM_CREDENTIALS=/etc/argos/fcm.json" >> /etc/argos/argos.env
fi
chown -R root:argos /etc/argos && chmod 640 /etc/argos/*

aws s3 cp --only-show-errors "s3://$OPS/despliegue/$VERSION/argos" /opt/argos/argos.nuevo
chmod 755 /opt/argos/argos.nuevo

for unit in api:serve worker:worker; do
  cat > /etc/systemd/system/argos-${unit%%:*}.service <<UNIT
[Unit]
Description=ARGOS ${unit%%:*}
After=network-online.target postgresql.service
Wants=network-online.target
Requires=postgresql.service

[Service]
User=argos
EnvironmentFile=/etc/argos/argos.env
ExecStart=/opt/argos/argos ${unit##*:}
Restart=always
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
UNIT
done

# --- Respaldo diario a S3 (se guardan 30 dias) ---
cat > /opt/argos/respaldo.sh <<BACKUP
#!/bin/bash
set -euo pipefail
f=\$(mktemp /var/lib/pgsql/respaldo.XXXXXX); trap 'rm -f "\$f"' EXIT
chown postgres "\$f"
cd /tmp && sudo -u postgres pg_dump -Fc -f "\$f" argos
aws s3 cp --only-show-errors "\$f" "s3://$OPS/respaldos/argos-\$(date -u +%Y%m%dT%H%M%SZ).dump"
BACKUP
chmod 755 /opt/argos/respaldo.sh
cat > /etc/systemd/system/argos-respaldo.service <<UNIT
[Unit]
Description=Respaldo de la base de ARGOS a S3
[Service]
Type=oneshot
ExecStart=/opt/argos/respaldo.sh
UNIT
cat > /etc/systemd/system/argos-respaldo.timer <<UNIT
[Unit]
Description=Respaldo diario de ARGOS (2:00 de Guatemala)
[Timer]
OnCalendar=*-*-* 08:00:00 UTC
Persistent=true
[Install]
WantedBy=timers.target
UNIT
install -d /etc/systemd/journald.conf.d
printf '[Journal]\nSystemMaxUse=300M\n' > /etc/systemd/journald.conf.d/argos.conf
systemctl restart systemd-journald
systemctl daemon-reload

# --- Respaldo previo, migraciones y arranque ---
if systemctl is-active -q argos-api; then systemctl start argos-respaldo.service; fi
set -a; . /etc/argos/argos.env; set +a
runuser -u argos -- /opt/argos/argos.nuevo migrate up
[ -f /opt/argos/argos ] && cp -p /opt/argos/argos /opt/argos/argos.anterior
mv -f /opt/argos/argos.nuevo /opt/argos/argos
systemctl enable -q --now argos-respaldo.timer
systemctl enable -q argos-api argos-worker
systemctl restart argos-api argos-worker
for _ in $(seq 30); do curl -fsS -o /dev/null http://127.0.0.1:8000/api/v1/health/ready 2>/dev/null && break; sleep 1; done
curl -sS http://127.0.0.1:8000/api/v1/health/ready; echo
systemctl is-active postgresql argos-api argos-worker argos-respaldo.timer
free -m | head -3
