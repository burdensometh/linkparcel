package vm

import (
	"errors"
	"fmt"
	"math"

	"linkparcel/object"
)

func displaced(base uint64, delta int32) (uint64, error) {
	if delta < 0 {
		amount := uint64(-int64(delta))
		if amount > base {
			return 0, errors.New("relative address underflow")
		}
		return base - amount, nil
	}
	amount := uint64(delta)
	if amount > math.MaxUint64-base {
		return 0, errors.New("relative address overflow")
	}
	return base + amount, nil
}

func (m *Machine) branch(e *Event, delta int32) error {
	target, err := displaced(e.Next, delta)
	if err != nil {
		return err
	}
	if _, err := m.memory.span(target, 1, Execute); err != nil {
		return err
	}
	e.Next = target
	return nil
}

func (m *Machine) change(e *Event, register uint8, value uint64) {
	before := m.state.Registers[register]
	if before != value {
		e.Changed = &RegisterChange{Register: register, Before: before, After: value}
	}
}

func (m *Machine) execute(i object.DecodedInstruction, e *Event) error {
	dst, src := i.Register[0], i.Register[1]
	a, b := m.state.Registers[dst], m.state.Registers[src]
	switch i.Op {
	case object.Halt:
		m.state.Halted = true
	case object.Nop:
	case object.MovI:
		m.change(e, dst, i.Immediate)
	case object.Mov:
		m.change(e, dst, b)
	case object.Add:
		m.change(e, dst, a+b)
	case object.Sub:
		m.change(e, dst, a-b)
	case object.Mul:
		m.change(e, dst, a*b)
	case object.And:
		m.change(e, dst, a&b)
	case object.Or:
		m.change(e, dst, a|b)
	case object.Xor:
		m.change(e, dst, a^b)
	case object.Shl:
		m.change(e, dst, a<<(b&63))
	case object.Shr:
		m.change(e, dst, a>>(b&63))
	case object.Load8, object.Load64:
		width := uint64(1)
		if i.Op == object.Load64 {
			width = 8
		}
		value, err := m.memory.readNumber(b, width)
		if err != nil {
			return err
		}
		m.change(e, dst, value)
	case object.Store8, object.Store64:
		width := uint64(1)
		if i.Op == object.Store64 {
			width = 8
		}
		record, err := m.memory.writeNumber(a, width, b)
		if err != nil {
			return err
		}
		e.Write = record
	case object.Jmp, object.JmpShort:
		return m.branch(e, i.Displacement)
	case object.Jz, object.JzShort:
		if a == 0 {
			return m.branch(e, i.Displacement)
		}
	case object.Jnz, object.JnzShort:
		if a != 0 {
			return m.branch(e, i.Displacement)
		}
	case object.Call:
		return m.call(e, i.Displacement)
	case object.Ret:
		return m.ret(e)
	case object.Push:
		if len(m.stack) >= m.depth {
			return errors.New("value stack overflow")
		}
		m.stack = append(m.stack, a)
	case object.Pop:
		if len(m.stack) == 0 {
			return errors.New("value stack underflow")
		}
		last := len(m.stack) - 1
		m.change(e, dst, m.stack[last])
		m.stack = m.stack[:last]
	case object.Cmp:
		m.state.Comparison = compareSigned(int64(a), int64(b))
	case object.Jlt:
		if m.state.Comparison < 0 {
			return m.branch(e, i.Displacement)
		}
	case object.Lea:
		value, err := displaced(e.Next, i.Displacement)
		if err != nil {
			return err
		}
		m.change(e, dst, value)
	default:
		return fmt.Errorf("unsupported instruction %#x", i.Op)
	}
	return nil
}

func compareSigned(a, b int64) int8 {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func (m *Machine) call(e *Event, delta int32) error {
	if len(m.calls) >= m.depth {
		return errors.New("call stack overflow")
	}
	returnAddress := e.Next
	if err := m.branch(e, delta); err != nil {
		return err
	}
	m.calls = append(m.calls, returnAddress)
	return nil
}

func (m *Machine) ret(e *Event) error {
	if len(m.calls) == 0 {
		return errors.New("call stack underflow")
	}
	last := len(m.calls) - 1
	target := m.calls[last]
	if _, err := m.memory.span(target, 1, Execute); err != nil {
		return err
	}
	m.calls = m.calls[:last]
	e.Next = target
	return nil
}
