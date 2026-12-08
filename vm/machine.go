package vm

import (
	"context"
	"errors"
	"fmt"
	"math"

	"linkparcel/image"
	"linkparcel/object"
)

const (
	DefaultStackDepth = 1024
	DefaultRunBudget  = 100000
	MaxTraceEvents    = 100000
)

type Options struct {
	MaxMemoryBytes uint64
	MaxStackDepth  int
	EntrySymbol    string
	Registers      [object.RegisterCount]uint64
	// Base requests load-time rebasing of an image that carries rebase
	// information. Zero means the image runs at its linked addresses. A
	// nonzero Base is the new placement base; section alignment is reapplied
	// and every entry, export and relocation field is recomputed before the
	// machine is created. The decoded image is never modified.
	Base uint64
	// LoadBase and RebaseBase are alternative names for Base used by callers
	// that prefer the explicit load/rebase wording.
	LoadBase   uint64
	RebaseBase uint64
}

// rebaseBase resolves the requested placement base from the equivalent option
// fields. Zero means no rebasing; conflicting nonzero values are an error.
func (o Options) rebaseBase() (uint64, error) {
	base := o.Base
	for _, value := range []uint64{o.LoadBase, o.RebaseBase} {
		if value == 0 {
			continue
		}
		if base != 0 && base != value {
			return 0, fmt.Errorf("conflicting rebase base options")
		}
		base = value
	}
	return base, nil
}

// LoadAt loads i as if it had been rebased to base. It is a convenience for
// callers that want the load-time rebase without constructing Options.
func LoadAt(i *image.Image, options Options, base uint64) (*Machine, error) {
	options.Base = base
	return Load(i, options)
}

type State struct {
	PC         uint64                       `json:"pc"`
	Registers  [object.RegisterCount]uint64 `json:"registers"`
	Comparison int8                         `json:"comparison"`
	Halted     bool                         `json:"halted"`
	Steps      uint64                       `json:"steps"`
	Calls      int                          `json:"call_depth"`
	Stack      int                          `json:"stack_depth"`
}

type Fault struct {
	PC        uint64 `json:"pc"`
	Operation string `json:"operation"`
	Cause     error  `json:"-"`
}

func (f *Fault) Error() string {
	return fmt.Sprintf("pc %#x %s: %v", f.PC, f.Operation, f.Cause)
}

func (f *Fault) Unwrap() error {
	return f.Cause
}

type RegisterChange struct {
	Register uint8  `json:"register"`
	Before   uint64 `json:"before"`
	After    uint64 `json:"after"`
}

type Event struct {
	Step        uint64          `json:"step"`
	PC          uint64          `json:"pc"`
	Next        uint64          `json:"next"`
	Instruction string          `json:"instruction"`
	Changed     *RegisterChange `json:"changed,omitempty"`
	Write       *WriteRecord    `json:"write,omitempty"`
}

type Machine struct {
	state  State
	memory *Memory
	stack  []uint64
	calls  []uint64
	depth  int
}

func Load(i *image.Image, options Options) (*Machine, error) {
	if err := i.Validate(); err != nil {
		return nil, err
	}
	base, err := options.rebaseBase()
	if err != nil {
		return nil, err
	}
	if base != 0 {
		rebased, err := image.Rebase(i, base)
		if err != nil {
			return nil, err
		}
		i = rebased
	}
	entry := i.Entry
	if options.EntrySymbol != "" {
		s, ok := i.Export(options.EntrySymbol)
		if !ok {
			return nil, fmt.Errorf("entry %q missing from image", options.EntrySymbol)
		}
		seg := i.Segments[s.Segment]
		if seg.Kind != object.Code || s.Offset >= seg.Size {
			return nil, fmt.Errorf("entry %q does not point to executable bytes", options.EntrySymbol)
		}
		entry = s.Address
	}
	memory, err := newMemory(i, options.MaxMemoryBytes)
	if err != nil {
		return nil, err
	}
	depth := options.MaxStackDepth
	if depth == 0 {
		depth = DefaultStackDepth
	}
	if depth < 1 || depth > 1<<20 {
		return nil, errors.New("invalid stack depth limit")
	}
	return &Machine{
		state:  State{PC: entry, Registers: options.Registers},
		memory: memory, depth: depth,
	}, nil
}

func (m *Machine) State() State {
	return m.state
}

func (m *Machine) Regions() []Region {
	return m.memory.Regions()
}

func (m *Machine) Read(address uint64, size uint32) ([]byte, error) {
	return m.memory.Read(address, size)
}

func (m *Machine) Step() (Event, error) {
	if m.state.Halted {
		return Event{}, errors.New("machine is halted")
	}
	if m.state.Steps == math.MaxUint64 {
		return Event{}, errors.New("machine step counter exhausted")
	}
	pc := m.state.PC
	ins, err := m.memory.instruction(pc)
	if err != nil {
		return Event{}, &Fault{PC: pc, Operation: "fetch", Cause: err}
	}
	e := Event{Step: m.state.Steps + 1, PC: pc, Next: pc + uint64(ins.Length), Instruction: ins.String()}
	if err := m.execute(ins, &e); err != nil {
		return Event{}, &Fault{PC: pc, Operation: ins.String(), Cause: err}
	}
	if e.Changed != nil {
		m.state.Registers[e.Changed.Register] = e.Changed.After
	}
	m.state.PC = e.Next
	m.state.Steps++
	m.state.Calls = len(m.calls)
	m.state.Stack = len(m.stack)
	return e, nil
}

type StopReason string

const (
	StoppedHalted     StopReason = "halted"
	StoppedBudget     StopReason = "budget"
	StoppedBreakpoint StopReason = "breakpoint"
	StoppedFault      StopReason = "fault"
	StoppedCanceled   StopReason = "canceled"
)

type RunOptions struct {
	Budget                uint64
	Breakpoints           []uint64
	TraceLimit            int
	SkipInitialBreakpoint bool
}

type Result struct {
	Reason       StopReason `json:"reason"`
	State        State      `json:"state"`
	Trace        []Event    `json:"trace,omitempty"`
	TraceDropped uint64     `json:"trace_dropped,omitempty"`
}

func (m *Machine) Run(ctx context.Context, options RunOptions) (Result, error) {
	if options.Budget == 0 {
		options.Budget = DefaultRunBudget
	}
	if options.TraceLimit < 0 || options.TraceLimit > MaxTraceEvents {
		return Result{}, errors.New("invalid trace limit")
	}
	breakpoints := make(map[uint64]bool, len(options.Breakpoints))
	for _, address := range options.Breakpoints {
		if _, err := m.memory.span(address, 1, Execute); err != nil {
			return Result{}, fmt.Errorf("breakpoint: %w", err)
		}
		breakpoints[address] = true
	}
	var r Result
	for count := uint64(0); ; count++ {
		switch {
		case m.state.Halted:
			return m.stop(r, StoppedHalted), nil
		case ctx.Err() != nil:
			return m.stop(r, StoppedCanceled), ctx.Err()
		case breakpoints[m.state.PC] && (count != 0 || !options.SkipInitialBreakpoint):
			return m.stop(r, StoppedBreakpoint), nil
		case count == options.Budget:
			return m.stop(r, StoppedBudget), nil
		}
		e, err := m.Step()
		if err != nil {
			return m.stop(r, StoppedFault), err
		}
		if len(r.Trace) < options.TraceLimit {
			r.Trace = append(r.Trace, e)
		} else if options.TraceLimit > 0 {
			r.TraceDropped++
		}
	}
}

func (m *Machine) stop(r Result, why StopReason) Result {
	r.Reason = why
	r.State = m.State()
	return r
}
