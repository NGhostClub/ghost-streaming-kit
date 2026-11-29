#!/usr/bin/env bash
# Started by cinema-bot.service. Secrets: BOT_API_TOKEN in main/bot.env (made by `ctl token create`),
# GG_CHAT_TOKEN in ~/.cinema-bot.env, both mode 600 and written as `export NAME=value`.
set -eu
cd "$HOME/cinema"
source main/bot.env
source "$HOME/.cinema-bot.env"
exec ./bin/bot -config main/bot.yaml
