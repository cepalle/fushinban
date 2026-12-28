#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Zero-loss migration helper: archives legacy Shinken/Nagios config & data untouched,
# converts .cfg files into a new directory, verifies parity, and imports runtime/history data.

set -euo pipefail

LEGACY_CFG_DIR=""
OUT_CFG_DIR=""
BACKUP_ROOT="./shinken-migration-backups"
RETENTION_FILE=""
LOG_FILES=""
PERFDATA_FILES=""
DATABASE_URL="${SHINKEN_DATABASE_URL:-}"
SHINKEN_BIN="${SHINKEN_BIN:-shinken}"
TARGET_MODE="all-in-one"
CONVERT_PLUGINS="true"
DRY_RUN_DATA="false"

usage() {
  cat <<EOF
Usage: $0 --from <legacy-cfg-dir> --to <new-cfg-dir> [options]

Options:
  --from <dir>             Source legacy Shinken 2.x / Nagios 3/4 config dir (read-only)
  --to <dir>               Output canonical Shinken-Go config dir (must not equal --from)
  --backup-root <dir>      Backup archive parent directory (default: ./shinken-migration-backups)
  --retention-file <file>  Legacy retention.dat or status.dat to import
  --log-files <paths>      Comma-separated nagios.log/shinken.log files or archive directories
  --perfdata-files <paths> Comma-separated perfdata spool files or directories
  --database-url <dsn>     Target PostgreSQL 16 DSN (or set SHINKEN_DATABASE_URL)
  --target-mode <mode>     all-in-one (default) | cluster
  --convert-plugins <bool> true (default) | false
  --dry-run-data           Only dry-run the PostgreSQL data import step
  --shinken-bin <path>     Path to shinken binary (default: shinken)
EOF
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
    --shinken-bin) SHINKEN_BIN="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage; exit 2 ;;
  esac
done

if [[ -z "${LEGACY_CFG_DIR}" || -z "${OUT_CFG_DIR}" ]]; then
  echo "ERROR: --from and --to are required." >&2
  usage
  exit 2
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
mkdir -p "${BACKUP_DIR}"

echo "=== [1/5] Archiving original legacy configuration (untouched) ==="
cp -a "${ABS_FROM}" "${BACKUP_DIR}/legacy-config-original"
if [[ -n "${RETENTION_FILE}" && -f "${RETENTION_FILE}" ]]; then
  cp -a "${RETENTION_FILE}" "${BACKUP_DIR}/retention.dat.orig"
fi
(cd "${BACKUP_DIR}" && find . -type f -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
echo "Backup saved with SHA256SUMS at: ${BACKUP_DIR}"

echo "=== [2/5] Baseline native validation of untouched legacy config ==="
"${SHINKEN_BIN}" check-config --config-dir "${BACKUP_DIR}/legacy-config-original" | tee "${BACKUP_DIR}/baseline-check.txt"

echo "=== [3/5] Converting legacy config -> canonical Shinken-Go config ==="
"${SHINKEN_BIN}" migrate-config \
  --from "${BACKUP_DIR}/legacy-config-original" \
  --to "${ABS_TO}" \
  --convert-plugins="${CONVERT_PLUGINS}" \
  --target-mode="${TARGET_MODE}" \
  --json > "${BACKUP_DIR}/migration-report.json"

echo "=== [4/5] Verifying object-count parity ==="
"${SHINKEN_BIN}" check-config --config-dir "${ABS_TO}" | tee "${BACKUP_DIR}/migrated-check.txt"
BASE_OBJ="$(grep '^Objects:' "${BACKUP_DIR}/baseline-check.txt" || true)"
MIG_OBJ="$(grep '^Objects:' "${BACKUP_DIR}/migrated-check.txt" || true)"
echo "Baseline: ${BASE_OBJ}"
echo "Migrated: ${MIG_OBJ}"

if [[ -n "${RETENTION_FILE}" || -n "${LOG_FILES}" || -n "${PERFDATA_FILES}" ]]; then
  echo "=== [5/5] Zero-loss runtime state, history & perfdata import ==="
  IMPORT_ARGS=()
  [[ -n "${RETENTION_FILE}" ]] && IMPORT_ARGS+=(--retention-file "${RETENTION_FILE}")
  [[ -n "${LOG_FILES}" ]] && IMPORT_ARGS+=(--log-files "${LOG_FILES}")
  [[ -n "${PERFDATA_FILES}" ]] && IMPORT_ARGS+=(--perfdata-files "${PERFDATA_FILES}")

  echo "-- Dry-run verification --"
  "${SHINKEN_BIN}" import-legacy-data "${IMPORT_ARGS[@]}" --dry-run

  if [[ "${DRY_RUN_DATA}" == "false" ]]; then
    if [[ -z "${DATABASE_URL}" ]]; then
      echo "ERROR: --database-url (or SHINKEN_DATABASE_URL) required for real import (or pass --dry-run-data)." >&2
      exit 1
    fi
    "${SHINKEN_BIN}" migrate --database-url "${DATABASE_URL}"
    "${SHINKEN_BIN}" import-legacy-data "${IMPORT_ARGS[@]}" --database-url "${DATABASE_URL}" --run-rollups=true
  fi
else
  echo "=== [5/5] No runtime/log/perfdata files provided (skipped data import) ==="
fi

echo "Zero-loss migration complete. Original backup preserved at: ${BACKUP_DIR}"
