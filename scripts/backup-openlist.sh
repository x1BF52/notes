#!/usr/bin/env bash
set -euo pipefail
umask 077

# Zero-RAM cron backup uploader for OpenList WebDAV:
# PocketBase's running instance generates consistent in-process daily ZIP backups
# into ${NOTES_DIR}/backups/ (configured automatically at 03:00, keeping 5 locally).
# This script uploads the newest backup ZIP to WebDAV without starting a second
# process against the live SQLite WAL.
#
# Required env (load from a chmod 600 env file):
#   WEBDAV_URL       e.g. https://pan.example.com/dav/ali/pi-backup/notes
#   WEBDAV_USER      e.g. pi-backup
#   WEBDAV_PASS      password
# Optional env:
#   NOTES_DIR        default: /opt/notes/pb_data
#   WEBDAV_INSECURE  set to "true" only for self-signed localhost TLS

NOTES_DIR="${NOTES_DIR:-/opt/notes/pb_data}"
WEBDAV_URL="${WEBDAV_URL:-}"
WEBDAV_USER="${WEBDAV_USER:-}"
WEBDAV_PASS="${WEBDAV_PASS:-}"
WEBDAV_INSECURE="${WEBDAV_INSECURE:-false}"

if [[ -z "$WEBDAV_URL" || -z "$WEBDAV_USER" || -z "$WEBDAV_PASS" ]]; then
  echo "error: WEBDAV_URL, WEBDAV_USER, and WEBDAV_PASS must be set" >&2
  exit 1
fi
if [[ "$WEBDAV_USER" == *$'\n'* || "$WEBDAV_USER" == *$'\r'* || "$WEBDAV_PASS" == *$'\n'* || "$WEBDAV_PASS" == *$'\r'* ]]; then
  echo "error: WEBDAV_USER and WEBDAV_PASS must not contain newlines" >&2
  exit 1
fi
if [[ "$WEBDAV_USER" == *:* ]]; then
  echo "error: WEBDAV_USER must not contain ':'" >&2
  exit 1
fi
python3 -c '
import sys, urllib.parse
u = urllib.parse.urlparse(sys.argv[1])
host = (u.hostname or "").lower()
if u.scheme == "https" and host:
    sys.exit(0)
if u.scheme == "http" and host in ("127.0.0.1", "localhost", "::1"):
    sys.exit(0)
print("error: non-loopback WEBDAV_URL must use https://", file=sys.stderr)
sys.exit(1)
' "$WEBDAV_URL"

WEBDAV_URL="${WEBDAV_URL%/}"
BACKUP_DIR="${NOTES_DIR}/backups"
STATE_FILE="${NOTES_DIR}/.last_backup_uploaded"

if [[ ! -d "$BACKUP_DIR" ]]; then
  echo "no backups directory yet: $BACKUP_DIR" >&2
  exit 0
fi

# Prevent overlapping cron runs
if command -v flock >/dev/null 2>&1; then
  exec 9>"${NOTES_DIR}/.backup.lock"
  flock -n 9 || { echo "backup uploader already running, skipping" >&2; exit 0; }
fi

# Pick newest backup ZIP (exclude temp files)
shopt -s nullglob
zips=( "${BACKUP_DIR}"/*.zip )
if (( ${#zips[@]} == 0 )); then
  echo "no backup zip files found in ${BACKUP_DIR}" >&2
  exit 0
fi
LATEST_FILE="$(ls -1t "${zips[@]}" | head -n 1)"
LATEST_NAME="$(basename "$LATEST_FILE")"

if [[ -f "$STATE_FILE" ]] && [[ "$(cat "$STATE_FILE")" == "$LATEST_NAME" ]]; then
  echo "already uploaded: ${LATEST_NAME}"
  exit 0
fi

# Escape backslash and double-quote for curl -K config syntax
escape_curl_str() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  printf '%s' "$s"
}

CURL_USER_LINE="$(printf 'user = "%s:%s"\n' "$(escape_curl_str "$WEBDAV_USER")" "$(escape_curl_str "$WEBDAV_PASS")")"
CURL_TLS_ARGS=()
if [[ "$WEBDAV_INSECURE" == "true" ]]; then
  CURL_TLS_ARGS+=(--insecure)
fi

# Ensure remote folder exists (accept 200/201/204/405)
MKCOL_CODE="$(curl -q -sS --connect-timeout 15 --max-time 60 ${CURL_TLS_ARGS[@]+"${CURL_TLS_ARGS[@]}"} -o /dev/null -w '%{http_code}' -X MKCOL \
  -K <(printf '%s\n' "$CURL_USER_LINE") \
  "${WEBDAV_URL}/" || true)"
if [[ "$MKCOL_CODE" != "201" && "$MKCOL_CODE" != "405" && "$MKCOL_CODE" != "200" && "$MKCOL_CODE" != "204" ]]; then
  echo "warning: MKCOL ${WEBDAV_URL}/ returned HTTP ${MKCOL_CODE}, attempting PUT anyway" >&2
fi

PUT_CODE="$(curl -q -sS --connect-timeout 15 --max-time 300 ${CURL_TLS_ARGS[@]+"${CURL_TLS_ARGS[@]}"} -o /dev/null -w '%{http_code}' -T "$LATEST_FILE" \
  -K <(printf '%s\n' "$CURL_USER_LINE") \
  "${WEBDAV_URL}/${LATEST_NAME}" || true)"

if [[ "$PUT_CODE" != "200" && "$PUT_CODE" != "201" && "$PUT_CODE" != "204" ]]; then
  echo "error: WebDAV PUT failed with HTTP ${PUT_CODE} for ${LATEST_NAME}" >&2
  exit 1
fi

printf '%s\n' "$LATEST_NAME" > "$STATE_FILE"
echo "uploaded ${LATEST_NAME} ($(stat -c%s "$LATEST_FILE" 2>/dev/null || wc -c < "$LATEST_FILE") bytes, HTTP ${PUT_CODE})"
