#!/bin/sh
# Restore a msgmcp backup created by deploy/backup.sh.
#
# Usage:
#   ./deploy/restore.sh ARCHIVE [--database-url DSN] [--age-identity FILE]
#                        [--secrets-dir DIR] [--force] [--skip-secrets]
#                        [--migrate]
#
# The target database must exist and be empty unless --force is used. Secrets
# are never overwritten unless --force is used. Without --database-url the
# restore goes through the Compose `postgres` service.
set -eu

umask 077

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
archive=''
database_url=${MSGMCP_DATABASE_URL:-${DATABASE_URL:-}}
age_identity=${BACKUP_AGE_IDENTITY:-"$root/secrets/age.key"}
secrets_dir="$root/secrets"
force=0
restore_secrets=1
run_migrate=0

usage() {
    sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//'
}

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        echo "restore.sh: sha256sum or shasum is required" >&2
        exit 1
    fi
}

psql_query() {
    if [ -n "$database_url" ]; then
        psql "$database_url" -Atc "$1"
    else
        (cd "$root" && docker compose exec -T postgres sh -c \
            'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "$1"' sh "$1")
    fi
}

if [ $# -gt 0 ]; then
    case $1 in
        -h|--help)
            usage
            exit 0
            ;;
        -*)
            ;;
        *)
            archive=$1
            shift
            ;;
    esac
fi

while [ $# -gt 0 ]; do
    case $1 in
        --database-url)
            database_url=$2
            shift 2
            ;;
        --age-identity)
            age_identity=$2
            shift 2
            ;;
        --secrets-dir)
            secrets_dir=$2
            shift 2
            ;;
        --force)
            force=1
            shift
            ;;
        --skip-secrets)
            restore_secrets=0
            shift
            ;;
        --migrate)
            run_migrate=1
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "restore.sh: unknown argument $1" >&2
            exit 2
            ;;
    esac
done

if [ -z "$archive" ]; then
    echo "restore.sh: an archive path is required" >&2
    usage >&2
    exit 2
fi
if [ ! -f "$archive" ]; then
    echo "restore.sh: archive not found: $archive" >&2
    exit 1
fi
if ! command -v age >/dev/null 2>&1; then
    echo "restore.sh: age is required (https://age-encryption.org)" >&2
    exit 1
fi
if [ ! -r "$age_identity" ]; then
    echo "restore.sh: age identity not readable: $age_identity" >&2
    exit 1
fi

if [ -f "$archive.sha256" ]; then
    expected=$(cat "$archive.sha256")
    actual=$(sha256_file "$archive")
    if [ "$expected" != "$actual" ]; then
        echo "restore.sh: checksum mismatch for $archive" >&2
        exit 1
    fi
else
    echo "restore.sh: warning: no $archive.sha256, checksum not verified" >&2
fi

stage=$(mktemp -d "${TMPDIR:-/tmp}/msgmcp-restore.XXXXXX")
cleanup() {
    rm -rf "$stage"
}
trap cleanup EXIT INT TERM

echo "decrypting archive..."
age -d -i "$age_identity" -o "$stage/archive.tar" "$archive"

if tar -tf "$stage/archive.tar" | grep -E '(^/|(^|/)\.\.(/|$))' >/dev/null 2>&1; then
    echo "restore.sh: archive contains unsafe paths" >&2
    exit 1
fi
tar -C "$stage" -xf "$stage/archive.tar"
if [ ! -s "$stage/pg.dump" ]; then
    echo "restore.sh: archive does not contain pg.dump" >&2
    exit 1
fi

if [ -n "$database_url" ]; then
    if ! command -v pg_restore >/dev/null 2>&1; then
        echo "restore.sh: pg_restore is required with --database-url" >&2
        exit 1
    fi
fi

table_count=$(psql_query "select count(*) from information_schema.tables where table_schema not in ('pg_catalog','information_schema');" | tr -d '[:space:]')
if [ "${table_count:-0}" != "0" ] && [ "$force" -ne 1 ]; then
    echo "restore.sh: target database is not empty ($table_count tables); use --force to overwrite" >&2
    exit 1
fi

echo "restoring database..."
if [ -n "$database_url" ]; then
    pg_restore --clean --if-exists --no-owner --no-privileges -d "$database_url" "$stage/pg.dump"
else
    (cd "$root" && docker compose exec -T postgres sh -c \
        'pg_restore --clean --if-exists --no-owner --no-privileges -U "$POSTGRES_USER" -d "$POSTGRES_DB"') \
        <"$stage/pg.dump"
fi

if [ "$run_migrate" -eq 1 ]; then
    echo "applying migrations..."
    if [ -n "$database_url" ]; then
        if [ -x "$root/bin/msgmcp" ]; then
            MSGMCP_DATABASE_URL="$database_url" "$root/bin/msgmcp" migrate
        else
            echo "restore.sh: warning: build bin/msgmcp or run migrations manually" >&2
        fi
    else
        (cd "$root" && docker compose run --rm migrate)
    fi
fi

if [ "$restore_secrets" -eq 1 ] && [ -d "$stage/secrets" ]; then
    mkdir -p "$secrets_dir"
    for file in "$stage"/secrets/*; do
        [ -f "$file" ] || continue
        name=$(basename "$file")
        if [ -e "$secrets_dir/$name" ] && [ "$force" -ne 1 ]; then
            echo "keep     $secrets_dir/$name"
            continue
        fi
        cp "$file" "$secrets_dir/$name"
        chmod 600 "$secrets_dir/$name"
        echo "restored $secrets_dir/$name"
    done
fi

echo "verifying..."
for table in accounts chats messages events audit_log; do
    count=$(psql_query "select count(*) from $table;" | tr -d '[:space:]')
    echo "  $table: $count"
done

echo
echo "restore complete."
echo "Next steps:"
echo "  1. If --migrate was not used, run: docker compose run --rm migrate"
echo "  2. Start the stack: docker compose up -d"
echo "  3. Check readiness: curl -fsS http://127.0.0.1:8080/readyz"
