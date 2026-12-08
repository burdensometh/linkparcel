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

`sh scripts/prune-demo.sh ./out/linkparcel out/prune-demo` repeats the demo with optional section pruning enabled and checks that the pruned image audits cleanly, runs to the same result and is byte-identical to the unpruned image because every demo section is reachable.

Use `linkparcel help` to list commands. Command options precede positional arguments. The tool reports format or execution failures with a nonzero exit code. `audit` and `diff` use status 3 for detected differences, and `run` uses status 4 when the instruction budget ends before a halt or breakpoint.

## Link and load contracts

- Explicit objects are included in command order. Defined local names bind within their object. Global strong definitions replace weak definitions, the first weak definition wins a weak tie, and duplicate selected strong definitions fail. An absent weak reference has address zero.
- An unresolved required root or strong relocation demand can pull one member from an archive. The solver searches archives in input order, active demands in discovery order and each member index in archive order. Each extraction restarts the search. An already satisfied name and an undefined weak reference do not trigger extraction.
- The layout orders sections by code, read-only data, data and BSS. Inside each class it preserves unit and section order. The base, optional kind anchors and power-of-two alignments determine addresses. Gaps consume address span but have no bytes in the image. BSS receives zero-filled memory solely at load time.
- Absolute fields hold `S + A`. A PC32 field holds `S + A - (P + 4)`. Here `S` is the selected symbol address, `A` the signed addend, and `P` the first byte of the field. Each field is range checked for its encoding before emission.
- An image verifies identities, payload lengths, hashes and the relationship between fixup formulas and actual field bytes. Auditing against original inputs additionally compares selected units, aligned addresses, symbol definitions, non-relocated bytes and field values.
- A loaded machine owns independent memory. Code permits instruction fetch. Read-only data permits loads. Data and BSS permit loads and stores. A single access must remain inside one segment. The virtual machine has sixteen 64-bit integer registers, separate bounded value and call stacks, and an instruction budget. Each instruction reports a fault at its original PC.
- `recipe` uses a local file tree supplied by the caller. Recipes can assemble source files, read existing objects or archives, and construct inline archives in member order. Use a controlled tree with regular files. The material inventory includes content digests and relative paths.

## Optional section pruning

`link` and `audit` accept `-gc-sections` (aliases `-prune`, `-prune-sections`, `-section-gc`); a recipe enables the same mode with `"gc_sections": true` (also accepted as `"prune"`, `"prune_sections"` or `"gc"`, and `recipe -gc-sections` overrides the recipe). The Go API toggles it through `Options.Prune` (equivalent `Options.GCSections` / `Options.PruneSections`) or `resolver.ResolvePruned` / `resolver.ResolveWithOptions(..., ResolveOptions{Prune: true})`. With the option off, linking is exactly the historical whole-unit behavior and existing images are unchanged.

When pruning is on:

- The entry symbol and every `-require`/`require` name are roots. Each root keeps the section holding its selected definition; a root not yet defined can extract an archive member under the usual search order.
- Liveness is a section-level fixed point: every relocation in a live section keeps the section defining its target — a local label in another section, the winning strong/weak global definition (including a definition in another unit), or the archive member needed to satisfy an unresolved strong demand. Archive extraction stays member-granular and keeps the documented input/demand/member ordering with restart after each extraction; once a member is extracted its sections are judged individually, so only reachable sections of that member survive.
- Missing symbols referenced solely by unreachable sections neither fail the link nor trigger archive extraction, and their relocations are not emitted. A strong reference inside a live section whose name remains unresolved still fails with `unresolved symbols`; an undefined weak reference in a live section keeps the existing rule and is emitted as an unbound zero field.
- The image lists and loads only live segments and the exports whose winning definition lies in a live section. Addresses and PC-relative fields are rebuilt over the retained sections in the same kind/unit/section order, so the encoded image verifies and executes directly. Extraction provenance still records the selected units and decisions.
- `audit` must be run with the same pruning option (and the same entry/require/layout options) to verify a pruned image against the original inputs; it reproduces the pruned closure and compares only retained segments, exports and relocation fields. Auditing a pruned image without the option resolves the full input closure and reports mismatches (or a resolution error).

See [FORMAT.md](FORMAT.md) for wire representation and assembly instruction syntax.
