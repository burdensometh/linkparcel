// Package prunetest exercises optional section-level pruning through the
// public Link/Audit API. It lives in its own package so its helpers and test
// names cannot collide with tests added to the root linkparcel package.
package prunetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"linkparcel"
	"linkparcel/archive"
	"linkparcel/image"
	"linkparcel/object"
	"linkparcel/resolver"
	"linkparcel/vm"
)

func assemble(t *testing.T, name, source string) *object.Object {
	t.Helper()
	o, err := object.Assemble(name, strings.NewReader(source))
	if err != nil {
		t.Fatalf("assemble %s: %v", name, err)
	}
	return o
}

func makeArchive(t *testing.T, name string, members ...*object.Object) *archive.Archive {
	t.Helper()
	inputs := make([]archive.Input, 0, len(members))
	for _, o := range members {
		inputs = append(inputs, archive.Input{Name: o.Name + ".lpo", Object: o})
	}
	a, err := archive.New(name, inputs)
	if err != nil {
		t.Fatalf("pack archive %s: %v", name, err)
	}
	return a
}

func hasExport(i *image.Image, name string) bool {
	_, ok := i.Export(name)
	return ok
}

func exportNames(i *image.Image) map[string]bool {
	out := make(map[string]bool, len(i.Exports))
	for _, e := range i.Exports {
		out[e.Name] = true
	}
	return out
}

func segmentKeys(i *image.Image) map[[2]int]bool {
	out := make(map[[2]int]bool, len(i.Segments))
	for _, s := range i.Segments {
		out[[2]int{s.Unit, s.Section}] = true
	}
	return out
}

func segmentNames(i *image.Image) map[string]bool {
	out := make(map[string]bool, len(i.Segments))
	for _, s := range i.Segments {
		out[s.Name] = true
	}
	return out
}

func demandNames(err error) []string {
	var unresolved *resolver.Unresolved
	if !errors.As(err, &unresolved) {
		return nil
	}
	names := make([]string, 0, len(unresolved.Demands))
	for _, d := range unresolved.Demands {
		names = append(names, d.Name)
	}
	return names
}

func assertDemandNames(t *testing.T, err error, want ...string) {
	t.Helper()
	got := demandNames(err)
	if len(got) != len(want) {
		t.Fatalf("unresolved demands %v, want %v (err=%v)", got, want, err)
	}
	wantSet := make(map[string]bool, len(want))
	for _, n := range want {
		wantSet[n] = true
	}
	for _, n := range got {
		if !wantSet[n] {
			t.Fatalf("unexpected unresolved demand %q in %v", n, got)
		}
	}
}

func runHalted(t *testing.T, i *image.Image, traceLimit int) vm.Result {
	t.Helper()
	machine, err := vm.Load(i, vm.Options{})
	if err != nil {
		t.Fatalf("load image: %v", err)
	}
	result, err := machine.Run(context.Background(), vm.RunOptions{TraceLimit: traceLimit})
	if err != nil {
		t.Fatalf("run image: %v", err)
	}
	if result.Reason != vm.StoppedHalted {
		t.Fatalf("run reason %s, state=%+v", result.Reason, result.State)
	}
	return result
}

func roundTrip(t *testing.T, i *image.Image) *image.Image {
	t.Helper()
	wire, err := image.Encode(i)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	reloaded, err := image.Decode(wire)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	reencoded, err := image.Encode(reloaded)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	if !bytes.Equal(wire, reencoded) {
		t.Fatal("image round trip is not byte stable")
	}
	return reloaded
}

// A dead section's strong missing symbol must not fail a pruned link, while
// the same input fails the default whole-unit link. The dead section, its
// global export and its relocation must all disappear from the image.
func TestPruneDropsDeadSectionAndIgnoredMissingRef(t *testing.T) {
	main := assemble(t, "main", `
.section .text code 16
.global _start
_start:
halt

.section .dead code 1
.global dead_fn
dead_fn:
call ghost_missing
`)
	inputs := []resolver.Input{{Label: "main.lpo", Object: main}}

	if _, err := linkparcel.Link(inputs, linkparcel.Options{}); err == nil {
		t.Fatal("default link expected unresolved ghost_missing")
	} else {
		assertDemandNames(t, err, "ghost_missing")
	}

	i, err := linkparcel.Link(inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatalf("pruned link should ignore dead-section missing symbol: %v", err)
	}
	if len(i.Segments) != 1 || i.Segments[0].Name != ".text" {
		t.Fatalf("expected only live .text segment, got %+v", i.Segments)
	}
	if names := exportNames(i); !names["_start"] || names["dead_fn"] {
		t.Fatalf("unexpected exports %v", names)
	}
	if len(i.Fixups) != 0 {
		t.Fatalf("dead-section relocation leaked into image: %+v", i.Fixups)
	}
	if len(i.Extractions) != 0 {
		t.Fatalf("unexpected extractions %+v", i.Extractions)
	}

	report, err := linkparcel.Audit(i, inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatalf("pruned audit error: %v", err)
	}
	if !report.OK() {
		t.Fatalf("pruned audit issues: %+v", report.Issues)
	}
	if _, err := linkparcel.Audit(i, inputs, linkparcel.Options{}); err == nil {
		t.Fatal("audit without the prune option must reproduce whole-unit resolution and fail")
	}

	reloaded := roundTrip(t, i)
	result := runHalted(t, reloaded, 10)
	if result.State.Registers[0] != 0 || len(result.Trace) != 1 {
		t.Fatalf("unexpected run %+v", result.State)
	}
}

// Pruning drives archive extraction from live demands only; a member pulled in
// for one live symbol is still pruned section by section, so an unresolvable
// strong reference inside its dead section is harmless. Dead-section demands
// must not pull the archive that provides them.
func TestPruneArchiveClosureIsSectionLiveness(t *testing.T) {
	main := assemble(t, "main", `
.section .text code 16
.global _start
.extern live_fn
.weakextern maybe
_start:
call live_fn
movi r2, maybe
halt

.section .deadcode code 1
.extern ghost_missing
.extern arch_only
dead_hook:
call ghost_missing
call arch_only
`)
	liveMember := assemble(t, "live", `
.section .text code 16
.global live_fn
live_fn:
movi r0, 7
ret

.section .extra data 8
.extern member_ghost
.extra_data:
.abs64 member_ghost
`)
	deadMember := assemble(t, "deadlib", `
.section .text code 16
.global arch_only
arch_only:
movi r0, 999
halt

.section .dead data 4
.global unused_data
unused_data:
.u32 42
`)
	libLive := makeArchive(t, "liblive", liveMember)
	libDead := makeArchive(t, "libdead", deadMember)
	inputs := []resolver.Input{
		{Label: "main.lpo", Object: main},
		{Label: "liblive.lpa", Archive: libLive},
		{Label: "libdead.lpa", Archive: libDead},
	}

	// The default closure extracts both archives and then fails on the two
	// strong ghosts hidden in dead sections.
	if _, err := linkparcel.Link(inputs, linkparcel.Options{}); err == nil {
		t.Fatal("default link expected dead-section unresolved symbols")
	} else {
		assertDemandNames(t, err, "ghost_missing", "member_ghost")
	}

	i, err := linkparcel.Link(inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatalf("pruned link: %v", err)
	}
	if len(i.Extractions) != 1 {
		t.Fatalf("expected exactly one extraction, got %+v", i.Extractions)
	}
	ex := i.Extractions[0]
	if ex.Demand.Name != "live_fn" || ex.Origin.Input != 1 || ex.Origin.Member != 0 || ex.Unit != 1 {
		t.Fatalf("wrong extraction record %+v", ex)
	}
	if ex.Demand.From == nil || ex.Demand.From.Unit != 0 || ex.Demand.From.Symbol < 0 {
		t.Fatalf("live demand should carry its relocation origin: %+v", ex.Demand.From)
	}

	keys := segmentKeys(i)
	if !keys[[2]int{0, 0}] || !keys[[2]int{1, 0}] || len(keys) != 2 {
		t.Fatalf("expected main.text and live.text only, got %v", keys)
	}
	names := segmentNames(i)
	for _, dead := range []string{".deadcode", ".extra", ".dead"} {
		if names[dead] {
			t.Fatalf("dead section %q present in pruned image", dead)
		}
	}
	exports := exportNames(i)
	if !exports["_start"] || !exports["live_fn"] ||
		exports["dead_hook"] || exports["arch_only"] || exports["unused_data"] || exports["extra_data"] {
		t.Fatalf("unexpected exports %v", exports)
	}

	var sawLiveCall, sawWeak bool
	for _, f := range i.Fixups {
		switch f.Name {
		case "live_fn":
			sawLiveCall = true
			if f.Unbound || f.Target == 0 {
				t.Fatalf("live call fixup not bound: %+v", f)
			}
		case "maybe":
			sawWeak = true
			if !f.Unbound || f.Target != 0 || f.Encoded != 0 {
				t.Fatalf("absent weak fixup must stay zero/unbound: %+v", f)
			}
		case "ghost_missing", "arch_only", "member_ghost":
			t.Fatalf("dead-section fixup leaked: %+v", f)
		}
	}
	if !sawLiveCall || !sawWeak {
		t.Fatalf("missing expected live fixups in %+v", i.Fixups)
	}

	report, err := linkparcel.Audit(i, inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatalf("pruned audit error: %v", err)
	}
	if !report.OK() {
		t.Fatalf("pruned audit issues: %+v", report.Issues)
	}

	reloaded := roundTrip(t, i)
	result := runHalted(t, reloaded, 40)
	if result.State.Registers[0] != 7 || result.State.Registers[2] != 0 || result.State.Steps != 5 {
		t.Fatalf("pruned program misbehaved: r0=%d r2=%d steps=%d",
			result.State.Registers[0], result.State.Registers[2], result.State.Steps)
	}
}

// Explicit -require names are roots even when nothing references them; a
// root satisfied by an archive member extracts that member, but the member's
// own unreachable sections are still pruned.
func TestPruneRequireRootFromArchive(t *testing.T) {
	plain := assemble(t, "plain", `
.section .text code 16
.global _start
_start:
halt
`)
	rootMember := assemble(t, "rootarch", `
.section .rtext code 16
.global root_keep
root_keep:
movi r0, 33
ret

.section .rdead data 4
.global root_dead
root_dead:
.u32 7
`)
	libRoot := makeArchive(t, "libroot", rootMember)
	inputs := []resolver.Input{
		{Label: "plain.lpo", Object: plain},
		{Label: "libroot.lpa", Archive: libRoot},
	}

	// Without the require root the archive is never touched.
	i, err := linkparcel.Link(inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(i.Extractions) != 0 || len(i.Segments) != 1 || !hasExport(i, "_start") || hasExport(i, "root_keep") {
		t.Fatalf("unexpected unrooted closure: segments=%d exports=%v extractions=%+v",
			len(i.Segments), exportNames(i), i.Extractions)
	}

	i, err = linkparcel.Link(inputs, linkparcel.Options{Prune: true, Require: []string{"root_keep"}})
	if err != nil {
		t.Fatalf("require-root link: %v", err)
	}
	if len(i.Extractions) != 1 {
		t.Fatalf("expected root extraction, got %+v", i.Extractions)
	}
	ex := i.Extractions[0]
	if ex.Demand.Name != "root_keep" || ex.Demand.From != nil {
		t.Fatalf("root demand must have no relocation origin: %+v", ex.Demand)
	}
	keys := segmentKeys(i)
	if !keys[[2]int{0, 0}] || !keys[[2]int{1, 0}] || len(keys) != 2 {
		t.Fatalf("expected plain.text and root member .rtext, got %v", keys)
	}
	exports := exportNames(i)
	if !exports["_start"] || !exports["root_keep"] || exports["root_dead"] {
		t.Fatalf("require-root exports wrong: %v", exports)
	}
	report, err := linkparcel.Audit(i, inputs, linkparcel.Options{Prune: true, Require: []string{"root_keep"}})
	if err != nil || !report.OK() {
		t.Fatalf("audit require-root: %+v %v", report, err)
	}
	runHalted(t, i, 10)
}

// A strong reference inside a live section must still fail under pruning.
func TestPruneLiveStrongMissingStillFails(t *testing.T) {
	bad := assemble(t, "bad", `
.section .text code 16
.global _start
_start:
call truly_missing
halt
`)
	inputs := []resolver.Input{{Label: "bad.lpo", Object: bad}}
	_, err := linkparcel.Link(inputs, linkparcel.Options{Prune: true})
	if err == nil {
		t.Fatal("expected live strong unresolved failure")
	}
	assertDemandNames(t, err, "truly_missing")

	// The same demand is reported by the resolver used internally by Audit.
	if _, err := resolver.ResolvePruned(inputs, []string{linkparcel.DefaultEntry}); err == nil {
		t.Fatal("ResolvePruned expected unresolved live demand")
	} else {
		assertDemandNames(t, err, "truly_missing")
	}
}

// Reachability follows relocations across sections and units, including local
// labels in other sections, and rebuilt addresses keep the program executable.
func TestPruneRecursiveReachabilityChain(t *testing.T) {
	main := assemble(t, "main", `
.section .text code 16
.global _start
.extern a_fn
_start:
call a_fn
halt
`)
	a := assemble(t, "a", `
.section .text code 16
.global a_fn
.extern b_fn
a_fn:
lea r1, aval
load64 r0, r1
call b_fn
ret

.section .rodata rodata 8
aval:
.u64 30
`)
	b := assemble(t, "b", `
.section .text code 16
.global b_fn
b_fn:
movi r3, 12
add r0, r3
ret

.section .junk data 1
.global junk
junk:
.byte 9
`)
	inputs := []resolver.Input{
		{Label: "main.lpo", Object: main},
		{Label: "a.lpo", Object: a},
		{Label: "b.lpo", Object: b},
	}
	i, err := linkparcel.Link(inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatalf("chain link: %v", err)
	}
	keys := segmentKeys(i)
	wantKeys := map[[2]int]bool{
		{0, 0}: true, // main .text
		{1, 0}: true, // a .text
		{1, 1}: true, // a .rodata (local aval reachable via lea)
		{2, 0}: true, // b .text (b_fn reachable via call)
	}
	if len(keys) != len(wantKeys) {
		t.Fatalf("expected %d live sections, got %v", len(wantKeys), keys)
	}
	for k := range wantKeys {
		if !keys[k] {
			t.Fatalf("expected live section %v in %v", k, keys)
		}
	}
	if segmentNames(i)[".junk"] {
		t.Fatal("unreferenced b.junk section survived pruning")
	}
	if exportNames(i)["junk"] {
		t.Fatal("junk export survived pruning")
	}
	report, err := linkparcel.Audit(i, inputs, linkparcel.Options{Prune: true})
	if err != nil || !report.OK() {
		t.Fatalf("chain audit: %+v %v", report, err)
	}
	result := runHalted(t, i, 40)
	if result.State.Registers[0] != 42 {
		t.Fatalf("expected 30 (rodata) + 12 (b_fn) = 42, got r0=%d", result.State.Registers[0])
	}
}

// Resolve accepts the legacy two-argument form and an optional trailing
// prune bool (and ResolvePruned / ResolveWithOptions cover the explicit API).
func TestResolveVariadicPruneFlag(t *testing.T) {
	main := assemble(t, "variadic", `
.section .text code 1
.global _start
_start:
halt
.section .dead code 1
call dead_ghost
`)
	inputs := []resolver.Input{{Label: "variadic.lpo", Object: main}}
	roots := []string{linkparcel.DefaultEntry}

	if _, err := resolver.Resolve(inputs, roots); err == nil {
		t.Fatal("legacy Resolve should see the dead-section strong ghost")
	} else {
		assertDemandNames(t, err, "dead_ghost")
	}
	plan, err := resolver.Resolve(inputs, roots, true)
	if err != nil {
		t.Fatalf("Resolve(..., true) should prune dead section: %v", err)
	}
	if plan.Live == nil || !plan.Live[resolver.SectionRef{Unit: 0, Section: 0}] {
		t.Fatalf("entry section should be live, mask=%v", plan.Live)
	}
	if plan.Live[resolver.SectionRef{Unit: 0, Section: 1}] {
		t.Fatalf("dead section should not be live, mask=%v", plan.Live)
	}
}

// The equivalent option spellings all enable the same pruning behavior.
func TestPruneOptionAliases(t *testing.T) {
	main := assemble(t, "alias", `
.section .text code 1
.global _start
_start:
halt
.section .dead code 1
.global dead
dead:
call no_such_symbol
`)
	inputs := []resolver.Input{{Label: "alias.lpo", Object: main}}
	for _, opts := range []linkparcel.Options{
		{Prune: true},
		{GCSections: true},
		{PruneSections: true},
	} {
		i, err := linkparcel.Link(inputs, opts)
		if err != nil {
			t.Fatalf("options %+v: %v", opts, err)
		}
		if len(i.Segments) != 1 || hasExport(i, "dead") {
			t.Fatalf("options %+v did not prune: segments=%+v exports=%v", opts, i.Segments, exportNames(i))
		}
	}
}

// The file-backed demo recipe with gc_sections produces the same image as the
// default recipe, audits cleanly with the same option and runs to 42.
func TestPruneRecipeDemoEquivalence(t *testing.T) {
	gcFile, err := os.Open("../testdata/demo/recipe-gc.json")
	if err != nil {
		t.Fatal(err)
	}
	gcRecipe, err := linkparcel.ReadRecipe(gcFile)
	gcFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	gcMaterialized, err := gcRecipe.Materialize(os.DirFS("../testdata/demo"))
	if err != nil {
		t.Fatal(err)
	}
	if !gcMaterialized.Options.Pruning() {
		t.Fatal("gc_sections recipe field did not enable pruning")
	}
	gcImage, err := gcMaterialized.Link()
	if err != nil {
		t.Fatal(err)
	}
	if len(gcImage.Extractions) != 2 || len(gcImage.Segments) != 5 || len(gcImage.Exports) != 4 {
		t.Fatalf("pruned demo closure wrong: ex=%d seg=%d exp=%d",
			len(gcImage.Extractions), len(gcImage.Segments), len(gcImage.Exports))
	}
	report, err := gcMaterialized.Audit(gcImage)
	if err != nil || !report.OK() {
		t.Fatalf("recipe gc audit: %+v %v", report, err)
	}
	machine, err := vm.Load(gcImage, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	runResult, err := machine.Run(context.Background(), vm.RunOptions{TraceLimit: 40})
	if err != nil {
		t.Fatal(err)
	}
	if runResult.Reason != vm.StoppedHalted || runResult.State.Registers[0] != 42 ||
		runResult.State.Registers[2] != 0 || len(runResult.Trace) != 14 {
		t.Fatalf("pruned demo run wrong: reason=%s r0=%d r2=%d trace=%d",
			runResult.Reason, runResult.State.Registers[0], runResult.State.Registers[2], len(runResult.Trace))
	}
	resultAddress, ok := gcImage.Export("result")
	if !ok {
		t.Fatal("result export missing")
	}
	memory, err := machine.Read(resultAddress.Address, 8)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint64(memory) != 42 {
		t.Fatalf("result bytes %x", memory)
	}
	fresh, err := vm.Load(gcImage, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	freshMemory, err := fresh.Read(resultAddress.Address, 8)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint64(freshMemory) != 0 {
		t.Fatalf("fresh BSS result should be zero, got %x", freshMemory)
	}

	defFile, err := os.Open("../testdata/demo/recipe.json")
	if err != nil {
		t.Fatal(err)
	}
	defRecipe, err := linkparcel.ReadRecipe(defFile)
	defFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	defMaterialized, err := defRecipe.Materialize(os.DirFS("../testdata/demo"))
	if err != nil {
		t.Fatal(err)
	}
	defImage, err := defMaterialized.Link()
	if err != nil {
		t.Fatal(err)
	}
	gcWire, err := image.Encode(gcImage)
	if err != nil {
		t.Fatal(err)
	}
	defWire, err := image.Encode(defImage)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gcWire, defWire) {
		t.Fatal("pruned demo image differs from default demo image on a fully reachable closure")
	}
}

// Tampering with a live segment byte must be detected by the pruned audit.
func TestPruneAuditDetectsTamperedLiveByte(t *testing.T) {
	main := assemble(t, "tamper", `
.section .text code 16
.global _start
_start:
movi r0, 1
halt
`)
	inputs := []resolver.Input{{Label: "tamper.lpo", Object: main}}
	i, err := linkparcel.Link(inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatal(err)
	}
	s := &i.Segments[0]
	s.Data[0] ^= 0xff
	digest := sha256.Sum256(s.Data)
	s.Digest = hex.EncodeToString(digest[:])
	if err := i.Validate(); err != nil {
		t.Fatalf("re-digested tampered image should still self-validate: %v", err)
	}
	report, err := linkparcel.Audit(i, inputs, linkparcel.Options{Prune: true})
	if err != nil {
		t.Fatalf("audit returned error: %v", err)
	}
	if report.OK() {
		t.Fatal("audit accepted a tampered pruned image")
	}
	foundBytes := false
	for _, issue := range report.Issues {
		if issue.Field == "bytes" {
			foundBytes = true
		}
	}
	if !foundBytes {
		t.Fatalf("expected a bytes issue, got %+v", report.Issues)
	}
}
