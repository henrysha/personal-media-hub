#!/bin/zsh
# LaunchAgent wrapper: loads secrets from a private env file, then execs mediahub.
# Installed as ~/Library/Application Support/personal-media-hub/run-mediahub.sh (mode 0700).
set -eu

SUPPORT_DIR="${HOME}/Library/Application Support/personal-media-hub"
ENV_FILE="${MEDIAHUB_ENV_FILE:-${SUPPORT_DIR}/mediahub.env}"

if [[ ! -f "${ENV_FILE}" ]]; then
  print -u2 "run-mediahub: missing ${ENV_FILE}"
  exit 78  # EX_CONFIG
fi

# Refuse to start if the secrets file is readable by other users.
mode="$(stat -f '%Lp' "${ENV_FILE}")"
if [[ "${mode}" != "600" && "${mode}" != "400" ]]; then
  print -u2 "run-mediahub: ${ENV_FILE} must be mode 0600 (found ${mode}); run: chmod 600 '${ENV_FILE}'"
  exit 78
fi

set -a
source "${ENV_FILE}"
set +a

MEDIAHUB_BIN="${MEDIAHUB_BIN:-${SUPPORT_DIR}/bin/mediahub}"
exec "${MEDIAHUB_BIN}" serve
