#!/usr/bin/env bash
# Nightly maintenance: clean old logs, rotate reports, report disk usage.
set -uo pipefail

LOG_DIR="${SV_ARG_log_dir:-./logs}"
REPORT_DIR="${SV_ARG_report_dir:-./reports}"
KEEP_DAYS="${SV_ARG_keep_days:-7}"
DRY_RUN="${SV_ARG_dry_run:-false}"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"

echo "== maintenance start ${STAMP} =="
echo "log_dir=${LOG_DIR} report_dir=${REPORT_DIR} keep_days=${KEEP_DAYS} dry_run=${DRY_RUN}"

if [[ ! -d "${LOG_DIR}" ]]; then
  echo "log dir missing, creating ${LOG_DIR}"
  mkdir -p "${LOG_DIR}"
fi
mkdir -p "${REPORT_DIR}"

old_logs="$(find "${LOG_DIR}" -type f -name '*.log' -mtime "+${KEEP_DAYS}" | sort)"
old_count="$(printf '%s' "${old_logs}" | grep -c . || true)"
echo "found ${old_count} log file(s) older than ${KEEP_DAYS} day(s)"

freed=0
if [[ -n "${old_logs}" ]]; then
  while IFS= read -r f; do
    [[ -z "${f}" ]] && continue
    size="$(stat -c %s "${f}" 2>/dev/null || echo 0)"
    if [[ "${DRY_RUN}" == "true" ]]; then
      echo "[dry-run] would archive ${f} (${size} bytes)"
    else
      gzip -f "${f}" && echo "archived ${f} (${size} bytes)"
    fi
    freed=$((freed + size))
  done <<< "${old_logs}"
fi

old_archives="$(find "${LOG_DIR}" -type f -name '*.log.gz' -mtime "+$((KEEP_DAYS * 4))" | wc -l)"
echo "archives older than $((KEEP_DAYS * 4)) days eligible for removal: ${old_archives}"

report="${REPORT_DIR}/maintenance-${STAMP}.txt"
{
  echo "maintenance report ${STAMP}"
  echo "logs archived: ${old_count}"
  echo "bytes processed: ${freed}"
  echo "disk usage:"
  df -h "${LOG_DIR}" | tail -n +1
  echo "largest remaining logs:"
  find "${LOG_DIR}" -type f -name '*.log' -printf '%s %p\n' | sort -rn | head -n 5
} > "${report}"
echo "report written: ${report}"

total_logs="$(find "${LOG_DIR}" -type f -name '*.log' | wc -l)"
echo "remaining active logs: ${total_logs}"
echo "##SV_SUMMARY##"
echo "maintenance ok: archived=${old_count} bytes=${freed} report=${report}"
echo "##SV_SUMMARY##"
