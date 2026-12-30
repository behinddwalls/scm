#!/bin/sh
# Bazel runs this at the start of each build. With --stamp, the programs in cmd
# report this version.
echo "STABLE_SCM_VERSION $(git describe --tags --always --dirty 2>/dev/null || echo unknown)"
