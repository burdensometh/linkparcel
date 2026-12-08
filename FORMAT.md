# LinkParcel formats

All integers in binary headers, tables and relocatable fields are little endian. Table offsets are relative to the beginning of the table unless indicated otherwise. A label is a nonempty UTF-8 string of up to 255 bytes.

## Object, LPO1

The 20-byte header is the four-byte magic followed by four uint32 fields for object-name offset, section count, symbol count and relocation count. Three fixed-width tables follow.

| Table | Record |
| --- | --- |
| Section | Five uint32 fields for name offset, kind, alignment, size and file size |
| Symbol | Name offset and binding as uint32, section index as signed int32, offset and size as uint32 |
| Relocation | Four uint32 fields for section index, field offset, symbol index and kind, then one int64 addend |

Section kinds 1 through 4 denote code, read-only data, data and BSS. Bindings 1 through 3 denote local, strong and weak. Relocation kinds 1 through 3 denote ABS32, ABS64 and PC32. A symbol's section index is -1 for an undefined declaration.

Immediately after the tables, a uint32 gives the total name-table length. Names are serialized as a one-byte length followed by their UTF-8 bytes. Names must point to name boundaries. The object ends with initialized section payloads in section-table order. The file size of BSS is always zero. Relocation ranges may not intersect.

## Archive, LPA1

The 16-byte header is the magic followed by member count, export-name count and directory length as uint32. The directory starts with the length-prefixed archive name. Each member entry contains a length-prefixed member name, uint32 payload offset, uint32 payload length and 32 raw SHA-256 bytes. The offset is relative to the archive payload immediately after the directory. Member extents are contiguous.

Each export-name entry contains its length-prefixed name and uint32 provider count followed by providers. A provider consists of the uint32 member index and one binding byte, 1 for strong and 2 for weak. Export names are sorted as UTF-8 byte strings. Provider indexes are strictly increasing in each export entry.

A directory read checks metadata and extents. Extraction verifies that the member digest and decoded object agree with the index. Full archive verification extracts every member.

## Image, LPI1

The 12-byte header is the magic followed by uint32 manifest and payload lengths. A UTF-8 JSON manifest specifies ordered units, segments, symbols, archive decisions and applied fixups. Initialized segment payloads follow without padding in manifest order. The segment metadata includes the linked address, alignment, memory size, file size and lowercase hexadecimal SHA-256. Exports are sorted by name. BSS memory contains zeros on fresh load. The image entry names an exported, executable address within a code segment.

The manifest may carry a `rebase` array with one record per applied relocation field. Each record has `segment`, `offset`, `kind`, `addend`, `target_segment` and `target_offset`. The field itself is identified by `segment`+`offset`; `target_segment`+`target_offset` name the exact selected definition of the referenced symbol. `target_segment` is `-1` for an unresolved weak reference, whose address stays zero. The same target identity is mirrored on each `fixups` record as `target_segment` and `target_offset`.

A loader may place an anchor-free image (one linked without `--anchor` kind bases) at another base. It reruns the link placement over the manifest segment order: the cursor starts at the requested base and each segment is moved to the next address satisfying its own alignment. The entry, every export address and every absolute (`abs32`/`abs64`) and PC-relative (`pc32`) field are then recomputed with the new field place and the new target address from the identity records, using the same range checks as linking. Any field that does not encode at the new addresses rejects the load before execution. Rebasing always works on a private copy: the decoded image and its file are unchanged, and separate loads own independent memory. Images without a `rebase` table and with fixups (older images) run only at their linked addresses; an image whose stored layout does not reproduce the anchor-free alignment rule is refused for rebasing.

## Assembly

An assembly file consists of directives, labels and bytecode instructions. `#` begins a comment. Instruction operands use commas. Directive operands use whitespace.

| Syntax | Function |
| --- | --- |
| `.section name kind alignment` | Open a new section |
| `.section name` | Return to a previous section |
| `.global name`, `.weak name` | Declare a nonlocal binding |
| `.extern name`, `.weakextern name` | Declare an external symbol |
| `.size name n` | Give an existing definition its byte extent |
| `.align n`, `.zero n` | Pad to a boundary, or reserve a byte count |
| `.byte n ...`, `.u32 n ...`, `.u64 n ...` | Emit numeric fields |
| `.abs32 symbol+a`, `.abs64 symbol+a`, `.pc32 symbol+a` | Emit relocatable fields |

A reference can precede its label. Labels without binding directives are local. Symbols mentioned only by reference default to required externals. Registers are `r0` through `r15`.

| Instruction | Operands and effect |
| --- | --- |
| `halt`, `nop` | Halt or step without changing data |
| `movi`, `lea` | Destination and immediate value or absolute expression for movi, destination and displacement or PC-relative expression for lea |
| `mov` | Destination and source |
| `add`, `sub`, `mul`, `and`, `or`, `xor`, `shl`, `shr` | Destination and source, computing on both registers and writing the destination |
| `load8`, `load64` | Destination register followed by address register |
| `store8`, `store64` | Address register followed by value register |
| `cmp` | Two registers, compared as signed integers |
| `jmp`, `call`, `jlt` | Displacement or PC-relative symbol expression |
| `jz`, `jnz` | Condition register followed by displacement or PC-relative expression |
| `ret` | Pop a return address from the call stack and jump |
| `push`, `pop` | One register, using the value stack |

An instruction begins with a one-byte opcode. A register operand takes one byte. An immediate takes eight bytes and a displacement takes four bytes. Numeric displacements are measured from the next instruction. Arithmetic wraps modulo 2^64 and shift counts are masked to six bits.
