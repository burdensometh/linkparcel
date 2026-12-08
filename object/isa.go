package object

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
)

const RegisterCount = 16

type Opcode byte

const (
	Halt Opcode = iota
	MovI
	Mov
	Add
	Sub
	Mul
	And
	Or
	Xor
	Shl
	Shr
	Load8
	Load64
	Store8
	Store64
	Jmp
	Jz
	Jnz
	Call
	Ret
	Push
	Pop
	Cmp
	Jlt
	Lea
	Nop
	// Short branch forms are image-only encodings produced by the linker's
	// branch relaxation. They are appended after the long opcodes so every
	// opcode byte used by existing objects and images keeps its meaning.
	JmpShort
	JzShort
	JnzShort
)

type OperandKind uint8

const (
	Reg OperandKind = iota
	Immediate
	Displacement
	Disp8
)

type Instruction struct {
	Op       Opcode
	Name     string
	Operands []OperandKind
}

var instructions = [...]Instruction{
	{Halt, "halt", nil},
	{MovI, "movi", []OperandKind{Reg, Immediate}},
	{Mov, "mov", []OperandKind{Reg, Reg}},
	{Add, "add", []OperandKind{Reg, Reg}},
	{Sub, "sub", []OperandKind{Reg, Reg}},
	{Mul, "mul", []OperandKind{Reg, Reg}},
	{And, "and", []OperandKind{Reg, Reg}},
	{Or, "or", []OperandKind{Reg, Reg}},
	{Xor, "xor", []OperandKind{Reg, Reg}},
	{Shl, "shl", []OperandKind{Reg, Reg}},
	{Shr, "shr", []OperandKind{Reg, Reg}},
	{Load8, "load8", []OperandKind{Reg, Reg}},
	{Load64, "load64", []OperandKind{Reg, Reg}},
	{Store8, "store8", []OperandKind{Reg, Reg}},
	{Store64, "store64", []OperandKind{Reg, Reg}},
	{Jmp, "jmp", []OperandKind{Displacement}},
	{Jz, "jz", []OperandKind{Reg, Displacement}},
	{Jnz, "jnz", []OperandKind{Reg, Displacement}},
	{Call, "call", []OperandKind{Displacement}},
	{Ret, "ret", nil},
	{Push, "push", []OperandKind{Reg}},
	{Pop, "pop", []OperandKind{Reg}},
	{Cmp, "cmp", []OperandKind{Reg, Reg}},
	{Jlt, "jlt", []OperandKind{Displacement}},
	{Lea, "lea", []OperandKind{Reg, Displacement}},
	{Nop, "nop", nil},
	{JmpShort, "jmps", []OperandKind{Disp8}},
	{JzShort, "jzs", []OperandKind{Reg, Disp8}},
	{JnzShort, "jnzs", []OperandKind{Reg, Disp8}},
}

func LookupInstruction(name string) (Instruction, bool) {
	for _, spec := range instructions {
		if spec.Name == name {
			spec.Operands = append([]OperandKind(nil), spec.Operands...)
			return spec, true
		}
	}
	return Instruction{}, false
}

func operandSize(kind OperandKind) int {
	switch kind {
	case Reg:
		return 1
	case Immediate:
		return 8
	case Displacement:
		return 4
	case Disp8:
		return 1
	}
	return 0
}

func (spec Instruction) Size() int {
	size := 1
	for _, kind := range spec.Operands {
		size += operandSize(kind)
	}
	return size
}

func InstructionSize(op Opcode) (int, error) {
	if int(op) >= len(instructions) {
		return 0, fmt.Errorf("unknown opcode %#02x", byte(op))
	}
	return instructions[op].Size(), nil
}

type DecodedInstruction struct {
	Op           Opcode
	Length       uint8
	Register     [2]uint8
	Immediate    uint64
	Displacement int32
}

func DecodeInstruction(b []byte) (DecodedInstruction, error) {
	if len(b) == 0 {
		return DecodedInstruction{}, fmt.Errorf("missing instruction opcode")
	}
	op := Opcode(b[0])
	n, err := InstructionSize(op)
	if err != nil {
		return DecodedInstruction{}, err
	}
	if len(b) < n {
		return DecodedInstruction{}, fmt.Errorf("%s requires %d bytes, got %d", instructions[op].Name, n, len(b))
	}
	out := DecodedInstruction{Op: op, Length: uint8(n)}
	position, register := 1, 0
	for _, operand := range instructions[op].Operands {
		switch operand {
		case Reg:
			r := b[position]
			if r >= RegisterCount {
				return DecodedInstruction{}, fmt.Errorf("register %d out of range", r)
			}
			out.Register[register] = r
			register++
		case Immediate:
			out.Immediate = binary.LittleEndian.Uint64(b[position:])
		case Displacement:
			out.Displacement = int32(binary.LittleEndian.Uint32(b[position:]))
		case Disp8:
			out.Displacement = int32(int8(b[position]))
		}
		position += operandSize(operand)
	}
	return out, nil
}

func (i DecodedInstruction) String() string {
	if int(i.Op) >= len(instructions) {
		return fmt.Sprintf("opcode(%#x)", i.Op)
	}
	spec := instructions[i.Op]
	var args []string
	reg := 0
	for _, kind := range spec.Operands {
		switch kind {
		case Reg:
			args = append(args, "r"+strconv.Itoa(int(i.Register[reg])))
			reg++
		case Immediate:
			args = append(args, fmt.Sprintf("%#x", i.Immediate))
		case Displacement, Disp8:
			args = append(args, strconv.FormatInt(int64(i.Displacement), 10))
		}
	}
	if len(args) == 0 {
		return spec.Name
	}
	return spec.Name + " " + strings.Join(args, ", ")
}
