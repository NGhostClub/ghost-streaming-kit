#!/usr/bin/env bash
# Started by cinema-runner.service. The stream address (with the key) lives in ~/.cinema-stream.env,
# mode 600, as: export GG_RTMP_URL=rtmp://...
set -eu
cd "$HOME/cinema"
source "$HOME/.cinema-stream.env"
exec ./bin/runner -config main/channel.yaml
