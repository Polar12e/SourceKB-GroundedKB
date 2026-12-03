#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
directory="${EMBEDDING_MODEL_DIR:-$root/.cache/models/multilingual-e5-small}"
source_url=https://huggingface.co/intfloat/multilingual-e5-small/resolve/614241f622f53c4eeff9890bdc4f31cfecc418b3
mkdir -p "$directory"
temporary="$(mktemp -d "$directory/.download.XXXXXX")"
trap 'rm -rf "$temporary"' EXIT

fetch() {
  local name="$1" remote_path="$2" digest="$3"
  if printf '%s  %s\n' "$digest" "$directory/$name" | sha256sum --check --status; then
    return
  fi
  curl --fail --location --silent --show-error --retry 2 \
    "$source_url/$remote_path?download=true" --output "$temporary/$name"
  printf '%s  %s\n' "$digest" "$temporary/$name" | sha256sum --check
  mv "$temporary/$name" "$directory/$name"
}

fetch tokenizer.json tokenizer.json 0b44a9d7b51c3c62626640cda0e2c2f70fdacdc25bbbd68038369d14ebdf4c39
fetch model.onnx onnx/model_qint8_avx512_vnni.onnx dd476dd0c2514e9b9be83aeb3853fac0763e0bdf4a71645407587d77c48a2d88
