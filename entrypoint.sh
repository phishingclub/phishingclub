#!/bin/sh
# entrypoint for production docker compose

# get appuser uid/gid dynamically, fallback to 1000 if not found
APP_UID=$(id -u appuser 2>/dev/null || echo 1000)
APP_GID=$(id -g appuser 2>/dev/null || echo 1000)

# PHISHINGCLUB_DATABASE_ENGINE is checked on every start and used only when
# config.json is created, an existing config.json keeps its engine. With
# postgres the DSN is not written to the file, the server reads it from
# PHISHINGCLUB_DATABASE_DSN and the password from the file named in
# PHISHINGCLUB_DATABASE_PASSWORD_FILE on every start.
DB_ENGINE="${PHISHINGCLUB_DATABASE_ENGINE:-sqlite3}"
case "$DB_ENGINE" in
  sqlite3) DB_DSN="file:/app/data/db.sqlite3" ;;
  postgres) DB_DSN="" ;;
  *)
    echo "PHISHINGCLUB_DATABASE_ENGINE must be sqlite3 or postgres" >&2
    exit 1
    ;;
esac

# create default config.json with correct paths if missing
if [ ! -f /app/config/config.json ]; then
  (
    umask 077
    cat <<EOF > /app/config/config.json
{
  "acme": { "email": "" },
  "administration": {
    "tls_host": "localhost",
    "tls_auto": false,
    "tls_cert_path": "/app/config/certs/admin/public.pem",
    "tls_key_path": "/app/config/certs/admin/private.pem",
    "address": "0.0.0.0:8000"
  },
  "phishing": {
    "http": "0.0.0.0:8080",
    "https": "0.0.0.0:8443"
  },
  "database": {
    "engine": "$DB_ENGINE",
    "dsn": "$DB_DSN"
  },
  "log": {
    "path": "",
    "errorPath": ""
  },
  "ip_security": {
    "admin_allowed": [],
    "trusted_proxies": [],
    "trusted_ip_header": ""
  }
}
EOF
  )
fi

# if running as root, fix permissions and switch to appuser
if [ "$(id -u)" = "0" ]; then
  chown -R "$APP_UID:$APP_GID" /app/config /app/data 2>/dev/null || true
  exec su appuser -c "/app/phishingclub --config /app/config/config.json"
else
  exec /app/phishingclub --config /app/config/config.json
fi
