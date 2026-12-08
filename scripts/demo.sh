#!/usr/bin/env sh
set -eu

if [ "$#" -ne 2 ]; then
    printf '%s\n' 'usage: sh scripts/demo.sh /path/to/linkparcel /path/to/output' >&2
    exit 2
fi

bin=$1
out=$2
mkdir -p "$out"

"$bin" assemble -o "$out/main.lpo" testdata/demo/main.s
"$bin" assemble -o "$out/sum.lpo" testdata/demo/sum.s
"$bin" assemble -o "$out/bump.lpo" testdata/demo/bump.s
"$bin" assemble -o "$out/unused.lpo" testdata/demo/unused.s
"$bin" pack -o "$out/libearly.lpa" "$out/bump.lpo"
"$bin" pack -o "$out/liblate.lpa" "$out/sum.lpo" "$out/unused.lpo"
"$bin" verify "$out/libearly.lpa"
"$bin" verify "$out/liblate.lpa"
"$bin" link -o "$out/program.lpi" -manifest "$out/manifest.json" \
  "$out/main.lpo" "$out/libearly.lpa" "$out/liblate.lpa"
"$bin" verify "$out/program.lpi"
"$bin" audit "$out/program.lpi" "$out/main.lpo" "$out/libearly.lpa" "$out/liblate.lpa"
"$bin" map "$out/program.lpi"
"$bin" run -trace 25 -read result:8 "$out/program.lpi"
# Load the same rebase-capable image at another base, reapplying alignment.
"$bin" run --base 0x20000 -read result:8 "$out/program.lpi"
"$bin" rebase -o "$out/program-rebased.lpi" --base 0x2001 "$out/program.lpi"
"$bin" verify "$out/program-rebased.lpi"
"$bin" run -read result:8 "$out/program-rebased.lpi"
"$bin" audit --base 0x2001 "$out/program-rebased.lpi" \
  "$out/main.lpo" "$out/libearly.lpa" "$out/liblate.lpa"
"$bin" recipe -o "$out/recipe.lpi" testdata/demo/recipe.json
"$bin" recipe -verify "$out/recipe.lpi" testdata/demo/recipe.json
"$bin" diff "$out/program.lpi" "$out/recipe.lpi"
