#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Zero-loss migration helper (portable on Linux & stock macOS BSD tools):
# Archives legacy Shinken/Nagios config, retention, logs & perfdata untouched,
# converts .cfg files into a new directory, enforces strict object-count parity,
# and imports runtime/history data into the SQL database via FUSHINBAN_DATABASE_URL.

set -euo pipefail

LEGACY_CFG_DIR=""
OUT_CFG_DIR=""
BACKUP_ROOT="./fushinban-migration-backups"
RETENTION_FILE=""
LOG_FILES=""
PERFDATA_FILES=""
DATABASE_URL="${FUSHINBAN_DATABASE_URL:-}"
FUSHINBAN_BIN="${FUSHINBAN_BIN:-fushinban}"
TARGET_MODE="all-in-one"
CONVERT_PLUGINS="true"
DRY_RUN_DATA="false"

usage() {
  cat <<EOF
Usage: $0 --from <legacy-cfg-dir> --to <new-cfg-dir> [options]

Options:
  --from <dir>             Source legacy Shinken 2.x / Nagios 3/4 config dir (read-only)
  --to <dir>               Output canonical Fushinban config dir (must not equal --from)
  --backup-root <dir>      Backup archive parent directory (default: ./fushinban-migration-backups)
  --retention-file <file>  Legacy retention.dat or status.dat to back up and import
  --log-files <paths>      Comma-separated nagios.log/shinken.log files or archive dirs
  --perfdata-files <paths> Comma-separated perfdata spool files or directories
  --database-url <dsn>     Target database DSN (prefer setting FUSHINBAN_DATABASE_URL env var)
  --target-mode <mode>     all-in-one (default) | cluster
  --convert-plugins <bool> true (default) | false
  --dry-run-data           Only dry-run the database data import step
  --fushinban-bin <path>     Path to fushinban binary (default: fushinban)
EOF
}

trim() {
  printf '%s' "$1" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//'
}

hash_sha256_file() {
  local target="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${target}"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${target}"
  elif command -v openssl >/dev/null 2>&1; then
    local digest
    digest="$(openssl dgst -sha256 "${target}" | awk '{print $NF}')"
    printf '%s  %s\n' "${digest}" "${target}"
  else
    echo "ERROR: No SHA-256 tool found (expected sha256sum, shasum, or openssl)." >&2
    exit 1
  fi
}

backup_csv_paths() {
  local csv="$1"
  local dest_dir="$2"
  local label="$3"
  local idx=0
  local IFS=","
  local raw item base
  mkdir -p "${dest_dir}"
  for raw in ${csv}; do
    item="$(trim "${raw}")"
    if [[ -z "${item}" ]]; then
      continue
    fi
    if [[ ! -e "${item}" ]]; then
      echo "ERROR: ${label} path does not exist: ${item}" >&2
      exit 1
    fi
    idx=$((idx + 1))
    base="$(basename "${item}")"
    cp -Rp "${item}" "${dest_dir}/${idx}-${base}"
  done
}

extract_object_count() {
  local file="$1"
  local key="$2"
  awk -v k="${key}" '
    /^Objects:/ {
      for (i = 2; i <= NF; i++) {
        split($i, kv, "=")
        if (kv[1] == k) {
          print kv[2]
          found = 1
          exit
        }
      }
    }
    END { if (!found) exit 1 }
  ' "${file}" 2>/dev/null || true
}

count_timeperiods_in_dir() {
  local dir="$1"
  local total=0
  local cfg count
  while IFS= read -r cfg; do
    [[ -z "${cfg}" ]] && continue
    count="$(awk '
      BEGIN { in_tp = 0; is_template = 0; n = 0 }
      {
        line = $0
        sub(/[;#].*$/, "", line)
        low = tolower(line)
        if (!in_tp && low ~ /^[[:space:]]*define[[:space:]]+timeperiod([[:space:]]|\{|$)/) {
          in_tp = 1
          is_template = 0
        }
        if (in_tp) {
          if (low ~ /^[[:space:]]*register[[:space:]]+0([[:space:]]|$)/) {
            is_template = 1
          }
          if (index(line, "}") > 0) {
            if (!is_template) {
              n++
            }
            in_tp = 0
            is_template = 0
          }
        }
      }
      END { print n + 0 }
    ' "${cfg}")"
    total=$((total + count))
  done < <(find "${dir}" -type f -name '*.cfg' | LC_ALL=C sort)
  printf '%s\n' "${total}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --from) LEGACY_CFG_DIR="$2"; shift 2 ;;
    --to) OUT_CFG_DIR="$2"; shift 2 ;;
    --backup-root) BACKUP_ROOT="$2"; shift 2 ;;
    --retention-file) RETENTION_FILE="$2"; shift 2 ;;
    --log-files) LOG_FILES="$2"; shift 2 ;;
    --perfdata-files) PERFDATA_FILES="$2"; shift 2 ;;
    --database-url) DATABASE_URL="$2"; shift 2 ;;
    --target-mode) TARGET_MODE="$2"; shift 2 ;;
    --convert-plugins) CONVERT_PLUGINS="$2"; shift 2 ;;
    --dry-run-data) DRY_RUN_DATA="true"; shift ;;
    --fushinban-bin) FUSHINBAN_BIN="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage; exit 2 ;;
  esac
done

if [[ -z "${LEGACY_CFG_DIR}" || -z "${OUT_CFG_DIR}" ]]; then
  echo "ERROR: --from and --to are required." >&2
  usage
  exit 2
fi

if [[ ! -d "${LEGACY_CFG_DIR}" ]]; then
  echo "ERROR: --from directory does not exist: ${LEGACY_CFG_DIR}" >&2
  exit 1
fi

ABS_FROM="$(cd "${LEGACY_CFG_DIR}" && pwd)"
mkdir -p "${OUT_CFG_DIR}"
ABS_TO="$(cd "${OUT_CFG_DIR}" && pwd)"
if [[ "${ABS_FROM}" == "${ABS_TO}" ]]; then
  echo "ERROR: --to must be a different directory from --from so original legacy config stays untouched." >&2
  exit 1
fi

TS="$(date -u +%Y%m%dT%H%M%SZ)"
BACKUP_DIR="${BACKUP_ROOT}/migration-${TS}"
if [[ -e "${BACKUP_DIR}" ]]; then
  BACKUP_DIR="${BACKUP_ROOT}/migration-${TS}-$$"
fi
mkdir -p "${BACKUP_DIR}"

echo "=== [1/5] Archiving original legacy config, retention, logs & perfdata (untouched) ==="
cp -Rp "${ABS_FROM}" "${BACKUP_DIR}/legacy-config-original"

if [[ -n "${RETENTION_FILE}" ]]; then
  if [[ ! -f "${RETENTION_FILE}" ]]; then
    echo "ERROR: --retention-file does not exist: ${RETENTION_FILE}" >&2
    exit 1
  fi
  cp -Rp "${RETENTION_FILE}" "${BACKUP_DIR}/retention.dat.orig"
fi

if [[ -n "${LOG_FILES}" ]]; then
  backup_csv_paths "${LOG_FILES}" "${BACKUP_DIR}/legacy-logs-original" "--log-files"
fi

if [[ -n "${PERFDATA_FILES}" ]]; then
  backup_csv_paths "${PERFDATA_FILES}" "${BACKUP_DIR}/legacy-perfdata-original" "--perfdata-files"
fi

(
  cd "${BACKUP_DIR}"
  : > SHA256SUMS
  find . -type f ! -name SHA256SUMS | LC_ALL=C sort | while IFS= read -r rel; do
    hash_sha256_file "${rel}" >> SHA256SUMS
  done
)
echo "Backup saved with SHA256SUMS at: ${BACKUP_DIR}"

echo "=== [2/5] Baseline native validation of untouched legacy config ==="
"${FUSHINBAN_BIN}" check-config --config-dir "${BACKUP_DIR}/legacy-config-original" | tee "${BACKUP_DIR}/baseline-check.txt"

echo "=== [3/5] Converting legacy config -> canonical Fushinban config ==="
"${FUSHINBAN_BIN}" migrate-config \
  --from "${BACKUP_DIR}/legacy-config-original" \
  --to "${ABS_TO}" \
  --convert-plugins="${CONVERT_PLUGINS}" \
  --target-mode="${TARGET_MODE}" \
  --json > "${BACKUP_DIR}/migration-report.json"

echo "=== [4/5] Verifying object-count parity (hosts, services, contacts, commands, timeperiods) ==="
"${FUSHINBAN_BIN}" check-config --config-dir "${ABS_TO}" | tee "${BACKUP_DIR}/migrated-check.txt"

PARITY_FAILED=0
for obj in hosts services contacts commands; do
  base_cnt="$(extract_object_count "${BACKUP_DIR}/baseline-check.txt" "${obj}")"
  mig_cnt="$(extract_object_count "${BACKUP_DIR}/migrated-check.txt" "${obj}")"
  echo "  ${obj}: baseline=${base_cnt:-MISSING} migrated=${mig_cnt:-MISSING}"
  if [[ -z "${base_cnt}" || -z "${mig_cnt}" || "${base_cnt}" != "${mig_cnt}" ]]; then
    echo "ERROR: Parity mismatch for ${obj}: baseline=${base_cnt:-MISSING}, migrated=${mig_cnt:-MISSING}" >&2
    PARITY_FAILED=1
  fi
done

base_tp="$(extract_object_count "${BACKUP_DIR}/baseline-check.txt" "timeperiods")"
mig_tp="$(extract_object_count "${BACKUP_DIR}/migrated-check.txt" "timeperiods")"
if [[ -z "${base_tp}" || -z "${mig_tp}" ]]; then
  base_tp="$(extract_object_count "${BACKUP_DIR}/baseline-check.txt" "time_periods")"
  mig_tp="$(extract_object_count "${BACKUP_DIR}/migrated-check.txt" "time_periods")"
fi
if [[ -z "${base_tp}" || -z "${mig_tp}" ]]; then
  echo "  WARNING: fushinban check-config omitted timeperiods=; falling back to scanning *.cfg files (unreferenced files may skew counts)." >&2
  base_tp="$(count_timeperiods_in_dir "${BACKUP_DIR}/legacy-config-original")"
  mig_tp="$(count_timeperiods_in_dir "${ABS_TO}")"
fi
echo "  timeperiods: baseline=${base_tp:-MISSING} migrated=${mig_tp:-MISSING}"
if [[ -z "${base_tp}" || -z "${mig_tp}" || "${base_tp}" != "${mig_tp}" ]]; then
  echo "ERROR: Parity mismatch for timeperiods: baseline=${base_tp:-MISSING}, migrated=${mig_tp:-MISSING}" >&2
  PARITY_FAILED=1
fi

if [[ "${PARITY_FAILED}" -ne 0 ]]; then
  echo "ERROR: Object-count parity check FAILED. Aborting before cutover/import." >&2
  exit 1
fi
echo "Object-count parity verified: 100% match across hosts, services, contacts, commands, and timeperiods."

if [[ -n "${RETENTION_FILE}" || -n "${LOG_FILES}" || -n "${PERFDATA_FILES}" ]]; then
  echo "=== [5/5] Zero-loss runtime state, history & perfdata import ==="
  IMPORT_ARGS=()
  [[ -n "${RETENTION_FILE}" ]] && IMPORT_ARGS+=(--retention-file "${RETENTION_FILE}")
  [[ -n "${LOG_FILES}" ]] && IMPORT_ARGS+=(--log-files "${LOG_FILES}")
  [[ -n "${PERFDATA_FILES}" ]] && IMPORT_ARGS+=(--perfdata-files "${PERFDATA_FILES}")

  echo "-- Dry-run verification --"
  "${FUSHINBAN_BIN}" import-legacy-data "${IMPORT_ARGS[@]}" --dry-run

  if [[ "${DRY_RUN_DATA}" == "false" ]]; then
    if [[ -z "${DATABASE_URL}" ]]; then
      echo "ERROR: FUSHINBAN_DATABASE_URL (or --database-url) required for real import (or pass --dry-run-data)." >&2
      exit 1
    fi
    # Pass database DSN strictly via environment variable (never CLI argv).
    FUSHINBAN_DATABASE_URL="${DATABASE_URL}" "${FUSHINBAN_BIN}" migrate
    FUSHINBAN_DATABASE_URL="${DATABASE_URL}" "${FUSHINBAN_BIN}" import-legacy-data "${IMPORT_ARGS[@]}" --run-rollups=true
  fi
else
  echo "=== [5/5] No runtime/log/perfdata files provided (skipped data import) ==="
fi

echo "Zero-loss migration complete. Original backup preserved at: ${BACKUP_DIR}"
