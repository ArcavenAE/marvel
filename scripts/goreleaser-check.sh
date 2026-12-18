#!/usr/bin/env bash
# Today's gate: goreleaser check, its exit status passed through.
exec "${GORELEASER:-goreleaser}" check
