#!/usr/bin/env bash
# Ensures a local Ollama server is running and has the model Weaverloop's
# example topologies call pulled down.
#
# Ollama itself is *not* installed by this script — install it from
# https://ollama.com/download first (it ships as a normal Windows/Mac/Linux
# app, not something we want to silently script the install of). This
# script only handles "is it running" and "does it have the model".
#
# Model choice: llama3.2:3b — a small instruct model (~2GB download) that
# fits comfortably in 12GB of VRAM with headroom to spare, and is fast
# enough to pull and to run that it doesn't get in the way of iterating on
# the actual Phase 0/1 work. Bigger/better models are a later concern (see
# ROADMAP.md Phase 4, cost-aware model routing) — Phase 0 just needs
# *something* answering locally.
#
# Usage:
#   hack/pull-ollama-model.sh
#
# Env overrides (deliberately namespaced WEAVERLOOP_*, not the bare
# OLLAMA_MODEL/OLLAMA_HOST that other local Ollama tooling conventionally
# uses — a dev machine that already has Ollama set up for something else
# may well have OLLAMA_MODEL exported globally in the shell profile
# pointing at a *different* model. `${OLLAMA_MODEL:-llama3.2:3b}` would
# silently defer to that ambient value instead of Weaverloop's default,
# which is exactly what happened during development of this script: it
# silently pulled/re-verified a pre-existing, unrelated model instead of
# llama3.2:3b because OLLAMA_MODEL was already set in the dev shell. The
# WEAVERLOOP_ prefix sidesteps that collision entirely.):
#   WEAVERLOOP_OLLAMA_MODEL   (default: llama3.2:3b)
#   WEAVERLOOP_OLLAMA_HOST    (default: http://localhost:11434)
set -euo pipefail

OLLAMA_MODEL="${WEAVERLOOP_OLLAMA_MODEL:-llama3.2:3b}"
OLLAMA_HOST="${WEAVERLOOP_OLLAMA_HOST:-http://localhost:11434}"

log() { echo "[pull-ollama-model] $*"; }

if ! command -v ollama >/dev/null 2>&1; then
  echo "[pull-ollama-model] 'ollama' not found on PATH — install it from https://ollama.com/download" >&2
  exit 1
fi

# The Ollama desktop app / Windows service normally keeps its API server
# running in the background on port 11434. We check the API directly rather
# than assuming a particular process-management mechanism (service on
# Windows, launchd on Mac, systemd on Linux, or just `ollama serve` in a
# terminal) — whatever got it listening is fine.
if curl -fsS "${OLLAMA_HOST}/api/version" >/dev/null 2>&1; then
  log "Ollama server is already running at ${OLLAMA_HOST}"
else
  log "Ollama server not reachable at ${OLLAMA_HOST} — starting 'ollama serve' in the background"
  # nohup + disown so it survives this script exiting; redirected to a log
  # file under the repo's (gitignored) hack/.ollama-serve.log rather than
  # left attached to this shell.
  nohup ollama serve >"$(dirname "$0")/.ollama-serve.log" 2>&1 &
  disown || true

  # Poll instead of a fixed sleep — the server is usually ready in well
  # under a second, but we don't want a flaky failure on a slower machine.
  for _ in $(seq 1 30); do
    if curl -fsS "${OLLAMA_HOST}/api/version" >/dev/null 2>&1; then
      break
    fi
    sleep 1
  done
  if ! curl -fsS "${OLLAMA_HOST}/api/version" >/dev/null 2>&1; then
    echo "[pull-ollama-model] Ollama server didn't come up within 30s — check $(dirname "$0")/.ollama-serve.log" >&2
    exit 1
  fi
  log "Ollama server is up"
fi

if ollama list 2>/dev/null | awk '{print $1}' | grep -qx "$OLLAMA_MODEL"; then
  log "model '${OLLAMA_MODEL}' already pulled"
else
  log "pulling model '${OLLAMA_MODEL}' (small, but still a real download — this may take a few minutes)"
  ollama pull "$OLLAMA_MODEL"
fi

log "sanity-checking the model answers a prompt"
response=$(curl -fsS "${OLLAMA_HOST}/api/generate" \
  -d "{\"model\": \"${OLLAMA_MODEL}\", \"prompt\": \"Reply with exactly one word: OK\", \"stream\": false}" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin)["response"].strip())')

log "model responded: ${response}"
log "Ollama is ready with '${OLLAMA_MODEL}' at ${OLLAMA_HOST}"
