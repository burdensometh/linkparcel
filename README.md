# LinkParcel

LinkParcel is a relocatable object linker and a bounded interpreter for a small bytecode instruction set. It uses its own object, archive and image formats. The Go packages expose assembly, name resolution, layout, relocation, artifact inspection and execution independently.

## Build and run

Go 1.22 or newer and a POSIX shell are sufficient. The module has no external dependencies.

```sh
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0
go test ./...
go vet ./...
mkdir -p out
go build -trimpath -buildvcs=false -o out/linkparcel ./cmd/linkparcel
sh scripts/demo.sh ./out/linkparcel out/demo
```

The demo first assembles and archives four source files. The only archive members selected are the later library's `sum` and the earlier library's `bump`, in that order. The image starts at `0x1000` and ends at `0x1070`. The loaded machine halts after 14 instructions with register 0 and the eight bytes at `result` representing 42. Register 2 holds zero for the absent weak definition. The file-backed recipe builds an equivalent image and independently audits it against the sources.

Use `linkparcel help` to list commands. Command options precede positional arguments. The tool reports format or execution failures with a nonzero exit code. `audit` and `diff` use status 3 for detected differences, and `run` uses status 4 when the instruction budget ends before a halt or breakpoint.

## Link and load contracts

- Explicit objects are included in command order. Defined local names bind within their object. Global strong definitions replace weak definitions, the first weak definition wins a weak tie, and duplicate selected strong definitions fail. An absent weak reference has address zero.
- An unresolved required root or strong relocation demand can pull one member from an archive. The solver searches archives in input order, active demands in discovery order and each member index in archive order. Each extraction restarts the search. An already satisfied name and an undefined weak reference do not trigger extraction.
- The layout orders sections by code, read-only data, data and BSS. Inside each class it preserves unit and section order. The base, optional kind anchors and power-of-two alignments determine addresses. Gaps consume address span but have no bytes in the image. BSS receives zero-filled memory solely at load time.
- Absolute fields hold `S + A`. A PC32 field holds `S + A - (P + 4)`. Here `S` is the selected symbol address, `A` the signed addend, and `P` the first byte of the field. Each field is range checked for its encoding before emission.
- An image verifies identities, payload lengths, hashes and the relationship between fixup formulas and actual field bytes. Auditing against original inputs additionally compares selected units, aligned addresses, symbol definitions, non-relocated bytes and field values.
- Images linked without section-class anchors carry a `rebase` table with identity records for every field (the defining segment and symbol offset, or `-1` for an unresolved weak). `linkparcel run --base 0x... program.lpi` loads such an image at another base: the placement is recomputed in segment order with each section's original power-of-two alignment, and the entry, exports and all absolute and PC-relative fields are re-evaluated at the new addresses. Definitions that shared an original address still route to their own definition through the identity records; an unresolved weak reference remains address zero. A field that falls outside its encoding range aborts the load before execution, leaving the decoded image, its file and every other load's memory untouched. `linkparcel rebase -o moved.lpi --base 0x... program.lpi` writes the relocated image instead; the ordinary `run` command then executes it at its new base. Images without rebase information keep running at their linked addresses, and images linked with kind anchors are outside the rebasing scope and are rejected for a `--base` move.
- A loaded machine owns independent memory. Code permits instruction fetch. Read-only data permits loads. Data and BSS permit loads and stores. A single access must remain inside one segment. The virtual machine has sixteen 64-bit integer registers, separate bounded value and call stacks, and an instruction budget. Each instruction reports a fault at its original PC.
- `recipe` uses a local file tree supplied by the caller. Recipes can assemble source files, read existing objects or archives, and construct inline archives in member order. Use a controlled tree with regular files. The material inventory includes content digests and relative paths.

See [FORMAT.md](FORMAT.md) for wire representation and assembly instruction syntax.
