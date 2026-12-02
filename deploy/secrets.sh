#!/bin/sh
# Generate the Docker secret files used by compose.secrets.yaml.
#
# Usage:
#   cp .env.example .env    # set POSTGRES_PASSWORD and connector settings
#   ./deploy/secrets.sh
#
# Existing files are never overwritten: regenerating the Telegram session key
# would make the stored session undecryptable, and rotating the confirmation
# key invalidates pending confirmations (which expire in minutes anyway).
set -eu

umask 077
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
env_file="$root/.env"

# Read a value from .env without sourcing it: passwords may contain spaces or
# shell metacharacters. Quoted values are unquoted; comments are ignored.
value_from_env() {
    key=$1
    [ -f "$env_file" ] || return 0
    line=$(grep -E "^[[:space:]]*${key}=" "$env_file" | head -n 1 || true)
    [ -n "$line" ] || return 0
    value=${line#*=}
    case $value in
        \"*\") value=${value#\"}; value=${value%\"} ;;
        \'*\') value=${value#\'}; value=${value%\'} ;;
    esac
    printf '%s' "$value"
}

percent_encode() {
    if command -v python3 >/dev/null 2>&1; then
        python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$1"
    else
        printf '%s' "$1"
    fi
}

dir="${1:-$root/secrets}"
mkdir -p "$dir"

write_if_missing() {
    name=$1
    value=$2
    if [ -s "$dir/$name" ]; then
        echo "keep    secrets/$name"
        return
    fi
    printf '%s\n' "$value" >"$dir/$name"
    echo "created  secrets/$name"
}

POSTGRES_USER=${POSTGRES_USER:-$(value_from_env POSTGRES_USER)}
POSTGRES_PASSWORD=${POSTGRES_PASSWORD:-$(value_from_env POSTGRES_PASSWORD)}
POSTGRES_DB=${POSTGRES_DB:-$(value_from_env POSTGRES_DB)}
TELEGRAM_API_HASH=${TELEGRAM_API_HASH:-$(value_from_env TELEGRAM_API_HASH)}
TELEGRAM_BOT_TOKEN=${TELEGRAM_BOT_TOKEN:-$(value_from_env TELEGRAM_BOT_TOKEN)}
MSGMCP_WHATSAPP_STORE_DSN=${MSGMCP_WHATSAPP_STORE_DSN:-$(value_from_env MSGMCP_WHATSAPP_STORE_DSN)}

: "${POSTGRES_USER:=msgmcp}"
: "${POSTGRES_DB:=msgmcp}"
if [ -z "${POSTGRES_PASSWORD:-}" ]; then
    echo "deploy/secrets.sh: POSTGRES_PASSWORD is required in .env" >&2
    exit 1
fi

# Optional age key for encrypted backups. The private key stays in secrets/
# (gitignored) and must be stored offline with the other recovery material.
if command -v age-keygen >/dev/null 2>&1; then
    if [ ! -s "$dir/age.key" ]; then
        age-keygen -o "$dir/age.key" 2>/dev/null
        echo "created  secrets/age.key"
    else
        echo "keep    secrets/age.key"
    fi
    age-keygen -y "$dir/age.key" >"$dir/age_recipient"
    chmod 600 "$dir/age.key" "$dir/age_recipient"
fi

write_if_missing postgres_password "$POSTGRES_PASSWORD"
write_if_missing database_url "postgres://${POSTGRES_USER}:$(percent_encode "$POSTGRES_PASSWORD")@postgres:5432/${POSTGRES_DB}?sslmode=disable"
write_if_missing confirmation_key "$(openssl rand -base64 32)"
write_if_missing telegram_session_key "$(openssl rand -base64 32)"
write_if_missing telegram_api_hash "$TELEGRAM_API_HASH"
write_if_missing telegram_bot_token "$TELEGRAM_BOT_TOKEN"

# The WhatsApp store DSN is optional: fall back to the main database URL so the
# overlay always has a non-empty Docker secret. Replace it with a dedicated
# Postgres role that only sees wa_store for production use.
if [ -s "$dir/whatsapp_store_dsn" ]; then
    echo "keep    secrets/whatsapp_store_dsn"
elif [ -n "${MSGMCP_WHATSAPP_STORE_DSN:-}" ]; then
    printf '%s\n' "$MSGMCP_WHATSAPP_STORE_DSN" >"$dir/whatsapp_store_dsn"
    echo "created  secrets/whatsapp_store_dsn"
else
    printf '%s\n' "$(cat "$dir/database_url")" >"$dir/whatsapp_store_dsn"
    echo "created  secrets/whatsapp_store_dsn (main database; use a dedicated role in production)"
fi

echo
echo "Docker secrets are ready in $dir."
echo "Start the secure stack with:"
echo "  docker compose -f compose.yaml -f compose.secrets.yaml up --build -d"
