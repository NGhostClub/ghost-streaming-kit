#!/usr/bin/env bash
# Installs the two units as systemd USER services (no root needed, files stay in the home folder)
# and starts them. Run it on the server from this folder: bash install.sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$HOME/.config/systemd/user" "$HOME/cinema/main"
install -m 0644 "$here/cinema-runner.service" "$here/cinema-bot.service" "$HOME/.config/systemd/user/"
install -m 0755 "$here/service-runner.sh" "$here/service-bot.sh" "$HOME/cinema/main/"
systemctl --user daemon-reload

# user services only start at boot when the user is "lingering"
if [ "$(loginctl show-user "$USER" -p Linger --value)" != yes ]; then
  loginctl enable-linger "$USER" || echo "!! could not enable linger; run once: sudo loginctl enable-linger $USER"
fi

# a hand-started copy would hold the API port and the stream; stop it before the service takes over
pkill -x bot 2>/dev/null || true
pkill -x runner 2>/dev/null || true
sleep 3
pkill -x ffmpeg 2>/dev/null || true

systemctl --user enable --now cinema-runner.service cinema-bot.service
systemctl --user --no-pager --lines=0 status cinema-runner.service cinema-bot.service | grep -E "●|Active:|Loaded:"
echo "linger: $(loginctl show-user "$USER" -p Linger --value)"
