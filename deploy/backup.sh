#!/bin/sh
# Create an age-encrypted backup of the msgmcp Postgres database and the
# Docker secret files needed to bring the accounts back online.
#
# Usage:
#   ./deploy/backup.sh [--output DIR] [--database-url DSN]
#                      [--age-recipient KEY] [--retention-days N]
#                      [--no-secrets]
#
# Without --database-url the script dumps through the Compose `postgres`
# service, which is the default deployment because Postgres is not published.
#
# The archive contains session keys and is as sensitive as the database. Keep
# the age private key offline: `secrets/age.key` is never included in a backup.
set -eu

umask 077

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
output_dir=${BACKUP_DIR:-"$root/backups"}
database_url=${MSGMCP_DATABASE_URL:-${DATABASE_URL:-}}
age_recipient=${BACKUP_AGE_RECIPIENT:-}
retention_days=${BACKUP_RETENTION_DAYS:-30}
include_secrets=1

usage() {
    sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
}

# sha256_file prints the hex digest of one file, using the tools available on
# GNU/Linux and macOS.
sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        echo "backup.sh: sha256sum or shasum is required" >&2
        exit 1
    fi
}

version_string() {
    if [ -x "$root/bin/msgmcp" ]; then
        "$root/bin/msgmcp" version 2>/dev/null || echo unknown
    elif [ -f "$root/VERSION" ]; then
        cat "$root/VERSION"
    else
        echo unknown
    fi
}

while [ $# -gt 0 ]; do
    case $1 in
        --output)
            output_dir=$2
            shift 2
            ;;
        --database-url)
            database_url=$2
            shift 2
            ;;
        --age-recipient)
            age_recipient=$2
            shift 2
            ;;
        --retention-days)
            retention_days=$2
            shift 2
            ;;
        --no-secrets)
            include_secrets=0
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "backup.sh: unknown argument $1" >&2
            exit 2
            ;;
    esac
done

if ! command -v age >/dev/null 2>&1; then
    echo "backup.sh: age is required (https://age-encryption.org)" >&2
    exit 1
fi
if [ -z "$age_recipient" ] && [ -s "$root/secrets/age_recipient" ]; then
    age_recipient=$(cat "$root/secrets/age_recipient")
fi
if [ -z "$age_recipient" ]; then
    echo "backup.sh: no age recipient; run ./deploy/secrets.sh or set BACKUP_AGE_RECIPIENT" >&2
    exit 1
fi

case $retention_days in
    ''|*[!0-9]*)
        echo "backup.sh: --retention-days must be a positive integer" >&2
        exit 2
        ;;
esac

mkdir -p "$output_dir"
stage=$(mktemp -d "${TMPDIR:-/tmp}/msgmcp-backup.XXXXXX")
tar_file="${stage}.tar"
cleanup() {
    rm -rf "$stage" "$tar_file"
}
trap cleanup EXIT INT TERM

timestamp=$(date -u +%Y%m%dT%H%M%SZ)
archive="$output_dir/msgmcp-$timestamp.tar.age"

echo "dumping database..."
if [ -n "$database_url" ]; then
    if ! command -v pg_dump >/dev/null 2>&1; then
        echo "backup.sh: pg_dump is required with --database-url" >&2
        exit 1
    fi
    pg_dump --format=custom --no-owner --no-privileges --file "$stage/pg.dump" "$database_url"
else
    if ! command -v docker >/dev/null 2>&1; then
        echo "backup.sh: docker is required to dump the Compose postgres service" >&2
        exit 1
    fi
    (cd "$root" && docker compose exec -T postgres sh -c \
        'pg_dump --format=custom --no-owner --no-privileges -U "$POSTGRES_USER" -d "$POSTGRES_DB"') \
        >"$stage/pg.dump"
fi
if [ ! -s "$stage/pg.dump" ]; then
    echo "backup.sh: pg_dump produced an empty file" >&2
    exit 1
fi

dump_sum=$(sha256_file "$stage/pg.dump")
{
    printf 'created_at=%s\n' "$timestamp"
    printf 'msgmcp_version=%s\n' "$(version_string)"
    printf 'database_dump_sha256=%s\n' "$dump_sum"
    printf 'includes_secrets=%s\n' "$include_secrets"
} >"$stage/manifest.txt"

if [ "$include_secrets" -eq 1 ] && [ -d "$root/secrets" ]; then
    mkdir -p "$stage/secrets"
    for file in "$root"/secrets/*; do
        [ -f "$file" ] || continue
        name=$(basename "$file")
        # The age private key must never be stored inside an archive it
        # decrypts.
        [ "$name" = "age.key" ] && continue
        cp "$file" "$stage/secrets/$name"
        chmod 600 "$stage/secrets/$name"
    done
fi

echo "encrypting archive..."
tar -C "$stage" -cf "$tar_file" .
age -r "$age_recipient" -o "$archive" "$tar_file"
if [ ! -s "$archive" ]; then
    echo "backup.sh: encrypted archive is empty" >&2
    exit 1
fi
sha256_file "$archive" >"$archive.sha256"

find "$output_dir" -type f -name 'msgmcp-*.tar.age' -mtime +"$retention_days" -delete 2>/dev/null || true
find "$output_dir" -type f -name 'msgmcp-*.tar.age.sha256' -mtime +"$retention_days" -delete 2>/dev/null || true

echo "backup: $archive"
echo "sha256: $(cat "$archive.sha256")"
echo "restore with: ./deploy/restore.sh $archive"
