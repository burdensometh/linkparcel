#!/usr/bin/env sh
set -eu

if [ "$#" -ne 2 ]; then
    printf '%s\n' 'usage: sh scripts/prune-demo.sh /path/to/linkparcel /path/to/output' >&2
    exit 2
fi

bin=$1
out=$2
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
demo="$root/testdata/demo"
mkdir -p "$out"

# Assemble and archive the same four sources as the baseline demo.
"$bin" assemble -o "$out/main.lpo"      "$demo/main.s"
"$bin" assemble -o "$out/sum.lpo"       "$demo/sum.s"
"$bin" assemble -o "$out/bump.lpo"      "$demo/bump.s"
"$bin" assemble -o "$out/unused.lpo"  "$demo/unused.s"
"$bin" pack -o "$out/libearly.lpa" "$out/bump.lpo"
"$bin" pack -o "$out/liblate.lpa"  "$out/sum.lpo" "$out/unused.lpo"

# Section pruning on the command line. Every demo section is reachable from
# _start, so the pruned image is expected to match the unpruned layout.
"$bin" link -gc-sections -o "$out/program-gc.lpi" -manifest "$out/manifest-gc.json" \
  "$out/main.lpo" "$out/libearly.lpa" "$out/liblate.lpa"
"$bin" verify "$out/program-gc.lpi"
"$bin" audit -gc-sections "$out/program-gc.lpi" \
  "$out/main.lpo" "$out/libearly.lpa" "$out/liblate.lpa"
"$bin" map "$out/program-gc.lpi"
"$bin" run -trace 25 -read result:8 "$out/program-gc.lpi" > "$out/run-gc.json"

# The file-backed recipe carries gc_sections and its -verify audit must use
# the same option.
"$bin" recipe -o "$out/recipe-gc.lpi" "$demo/recipe-gc.json" > "$out/recipe-files.json"
"$bin" recipe -verify "$out/recipe-gc.lpi" "$demo/recipe-gc.json"
"$bin" diff "$out/program-gc.lpi" "$out/recipe-gc.lpi"

# Pruning must not change the fully reachable demo closure relative to a
# default link of the same inputs.
"$bin" link -o "$out/program.plain.lpi" \
  "$out/main.lpo" "$out/libearly.lpa" "$out/liblate.lpa"
"$bin" diff "$out/program.plain.lpi" "$out/program-gc.lpi"
