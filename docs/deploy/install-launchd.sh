#!/bin/zsh
# Installs and starts the mediahub LaunchAgent for the current user.
# Usage: docs/deploy/install-launchd.sh [path/to/mediahub]   (default: ./bin/mediahub)
#        docs/deploy/install-launchd.sh --env-only            (only create the 0600 env file)
set -eu

ENV_ONLY=0
if [[ "${1:-}" == "--env-only" ]]; then
  ENV_ONLY=1
  shift
fi

LABEL="com.personalmediahub.mediahub"
HERE="${0:A:h}"
BIN_SRC="${1:-${PWD}/bin/mediahub}"
SUPPORT_DIR="${HOME}/Library/Application Support/personal-media-hub"
LOG_DIR="${HOME}/Library/Logs/personal-media-hub"
AGENT_DIR="${HOME}/Library/LaunchAgents"
PLIST="${AGENT_DIR}/${LABEL}.plist"
DOMAIN="gui/$(id -u)"

# Values are shell-quoted with zsh's ${(qq)...} because the wrapper *sources* this file
# and the default path contains a space ("Application Support").
write_env_file() {
  mkdir -p "${SUPPORT_DIR}"
  chmod 700 "${SUPPORT_DIR}"
  if [[ ! -f "${SUPPORT_DIR}/mediahub.env" ]]; then
    local data_dir="${SUPPORT_DIR}/data"
    ( umask 077; cat > "${SUPPORT_DIR}/mediahub.env" <<ENV
# Secrets and settings for mediahub (mode 0600, sourced by run-mediahub.sh under zsh).
# Quote any value containing spaces or shell metacharacters with single quotes.
# Generate the hash with: mediahub hash-password
APP_HOST=127.0.0.1
APP_PORT=8080
DATA_DIR=${(qq)data_dir}
AUTH_SECRET=
HOUSEHOLD_PASSWORD_HASH=
SYNC_ENABLED=true
# Opt in to automatic background syncs (daily history/progress, weekly watchlist).
# Leave false to sync only via "Sync now" or "mediahub sync --once".
SYNC_SCHEDULE_ENABLED=false
BROWSER_RUNTIME=aside
ASIDE_CLI_PATH=
SYNC_INGEST_TOKEN=
ENV
    )
    print "Created ${SUPPORT_DIR}/mediahub.env — edit it before the agent can start."
  fi
  chmod 600 "${SUPPORT_DIR}/mediahub.env"
}

if (( ENV_ONLY )); then
  write_env_file
  exit 0
fi

[[ -x "${BIN_SRC}" ]] || { print -u2 "mediahub binary not found or not executable: ${BIN_SRC} (run: make build)"; exit 1; }

mkdir -p "${SUPPORT_DIR}/bin" "${LOG_DIR}" "${AGENT_DIR}"
chmod 700 "${SUPPORT_DIR}" "${LOG_DIR}"

install -m 0755 "${BIN_SRC}" "${SUPPORT_DIR}/bin/mediahub"
install -m 0700 "${HERE}/run-mediahub.sh" "${SUPPORT_DIR}/run-mediahub.sh"

# The runtime resolves reviewed collector scripts from ./collectors relative to the
# agent's WorkingDirectory, so ship a copy next to the binary (not group/world-writable).
REPO_COLLECTORS="${HERE:h:h}/collectors"
[[ -d "${REPO_COLLECTORS}" ]] || { print -u2 "collectors directory not found: ${REPO_COLLECTORS}"; exit 1; }
rm -rf "${SUPPORT_DIR}/collectors"
cp -R "${REPO_COLLECTORS}" "${SUPPORT_DIR}/collectors"
chmod -R go-w "${SUPPORT_DIR}/collectors"

write_env_file


sed "s|__HOME__|${HOME}|g" "${HERE}/${LABEL}.plist" > "${PLIST}"
chmod 644 "${PLIST}"
plutil -lint "${PLIST}"

launchctl bootout "${DOMAIN}/${LABEL}" 2>/dev/null || true
launchctl bootstrap "${DOMAIN}" "${PLIST}"
launchctl enable "${DOMAIN}/${LABEL}"
launchctl kickstart -k "${DOMAIN}/${LABEL}"
print "Installed. Logs: ${LOG_DIR}   Status: launchctl print ${DOMAIN}/${LABEL}"
