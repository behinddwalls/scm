#!/usr/bin/env bash
# Adds what "make start" needs and .env doesn't have yet: a token, and a free
# port for the server. Both stay the same from then on, so that a login keeps
# working. Compose reads .env by itself.
set -euo pipefail

umask 077
touch .env
# So that a last line without an end doesn't run into the next one.
if [ -n "$(tail -c 1 .env)" ]; then
  echo >> .env
fi

if ! grep -q '^SCM_ADMIN_TOKEN=' .env; then
  token=$(openssl rand -hex 32)
  echo "SCM_ADMIN_TOKEN=$token" >> .env
fi

if ! grep -q '^SCM_PORT=' .env; then
  # Systems hand out ports from 32768 up to whoever asks for any, so one from
  # there could be taken by the next start.
  port=$((20000 + RANDOM % 10000))
  while (exec 3<> "/dev/tcp/127.0.0.1/$port") 2> /dev/null; do
    port=$((20000 + RANDOM % 10000))
  done
  echo "SCM_PORT=$port" >> .env
fi
