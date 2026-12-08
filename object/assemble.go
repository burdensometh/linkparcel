package object

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

type assembly struct {
	obj          Object
	section      int
	sectionNames map[string]int
	symbolNames  map[string]int
	externals    map[string]bool
	declared     map[string]bool
	line         int
}

func Assemble(name string, in io.Reader) (*Object, error) {
	a := assembly{
		obj:          Object{Name: name},
		section:      NoSection,
		sectionNames: make(map[string]int),
		symbolNames:  make(map[string]int),
		externals:    make(map[string]bool),
		declared:     make(map[string]bool),
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		a.line++
		text := strings.TrimSpace(strings.SplitN(scanner.Text(), "#", 2)[0])
		if text == "" {
			continue
		}
		if err := a.parse(text); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", name, a.line, err)
		}
		if len(a.obj.Sections) > MaxSections || len(a.obj.Symbols) > MaxSymbols ||
			len(a.obj.Relocations) > MaxRelocations {
			return nil, fmt.Errorf("%s:%d: object table exceeds limit", name, a.line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s:%d: %w", name, a.line+1, err)
	}
	return &a.obj, a.obj.Validate()
}

func (a *assembly) parse(line string) error {
	if strings.HasSuffix(line, ":") {
		return a.define(strings.TrimSuffix(line, ":"))
	}
	fields := strings.Fields(line)
	if strings.HasPrefix(fields[0], ".") {
		return a.directive(fields[0], fields[1:])
	}
	spec, ok := LookupInstruction(fields[0])
	if !ok {
		return fmt.Errorf("unknown instruction %q", fields[0])
	}
	args := strings.TrimSpace(line[len(fields[0]):])
	var operands []string
	if args != "" {
		operands = strings.Split(args, ",")
		for i := range operands {
			operands[i] = strings.TrimSpace(operands[i])
		}
	}
	return a.emitInstruction(spec, operands)
}

func validIdentifier(name string) bool {
	if len(name) == 0 || len(name) > MaxName {
		return false
	}
	for i, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '.', c == '$':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

func (a *assembly) symbol(name string) int {
	if i, found := a.symbolNames[name]; found {
		return i
	}
	i := len(a.obj.Symbols)
	a.symbolNames[name] = i
	a.obj.Symbols = append(a.obj.Symbols, Symbol{Name: name, Binding: Strong, Section: NoSection})
	return i
}

func (a *assembly) define(name string) error {
	if !validIdentifier(name) || a.section < 0 {
		return fmt.Errorf("invalid label %q or missing section", name)
	}
	s, found := a.symbolNames[name]
	if !found {
		s = a.symbol(name)
	}
	symbol := &a.obj.Symbols[s]
	if symbol.Defined() || a.externals[name] {
		return fmt.Errorf("label %q is already defined or external", name)
	}
	symbol.Section = a.section
	symbol.Offset = a.obj.Sections[a.section].Size
	if !a.declared[name] {
		symbol.Binding = Local
	}
	return nil
}

func (a *assembly) directive(op string, args []string) error {
	switch op {
	case ".section":
		return a.changeSection(args)
	case ".global", ".weak", ".extern", ".weakextern":
		return a.changeBinding(op, args)
	case ".size":
		return a.setSize(args)
	case ".byte", ".u32", ".u64", ".abs32", ".abs64", ".pc32":
		return a.emitData(op, args)
	case ".zero", ".align":
		return a.space(op, args)
	default:
		return fmt.Errorf("unknown directive %q", op)
	}
}

func (a *assembly) changeSection(args []string) error {
	if len(args) == 1 {
		i, found := a.sectionNames[args[0]]
		if !found {
			return fmt.Errorf("unknown section %q", args[0])
		}
		a.section = i
		return nil
	}
	if len(args) != 3 || !validIdentifier(args[0]) {
		return fmt.Errorf("expected .section name kind alignment")
	}
	if _, exists := a.sectionNames[args[0]]; exists {
		return fmt.Errorf("section %q already exists", args[0])
	}
	kind := Kind(args[1])
	align, err := strconv.ParseUint(args[2], 0, 32)
	if err != nil || !kind.Valid() || !ValidAlignment(uint32(align)) {
		return fmt.Errorf("invalid section kind or alignment")
	}
	a.section = len(a.obj.Sections)
	a.sectionNames[args[0]] = a.section
	a.obj.Sections = append(a.obj.Sections, Section{
		Name: args[0], Kind: kind, Align: uint32(align),
	})
	return nil
}

func (a *assembly) changeBinding(op string, args []string) error {
	if len(args) != 1 || !validIdentifier(args[0]) {
		return fmt.Errorf("expected %s symbol", op)
	}
	index := a.symbol(args[0])
	s := &a.obj.Symbols[index]
	if op == ".extern" || op == ".weakextern" {
		if s.Defined() {
			return fmt.Errorf("defined symbol %q cannot be external", s.Name)
		}
		a.externals[s.Name] = true
	}
	if op == ".weak" || op == ".weakextern" {
		s.Binding = Weak
	} else {
		s.Binding = Strong
	}
	a.declared[s.Name] = true
	return nil
}

func (a *assembly) setSize(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("expected .size symbol bytes")
	}
	i, ok := a.symbolNames[args[0]]
	if !ok || !a.obj.Symbols[i].Defined() {
		return fmt.Errorf("unknown definition %q", args[0])
	}
	size, err := strconv.ParseUint(args[1], 0, 32)
	if err != nil {
		return err
	}
	a.obj.Symbols[i].Size = uint32(size)
	return nil
}

func (a *assembly) current() (*Section, error) {
	if a.section < 0 {
		return nil, fmt.Errorf("operation requires an active section")
	}
	return &a.obj.Sections[a.section], nil
}

func (a *assembly) reserve(n uint32) error {
	s, err := a.current()
	if err != nil {
		return err
	}
	if uint64(s.Size)+uint64(n) > MaxSectionSize {
		return fmt.Errorf("section %q exceeds size limit", s.Name)
	}
	s.Size += n
	if s.Kind != BSS {
		s.Data = append(s.Data, make([]byte, n)...)
	}
	return nil
}

func (a *assembly) append(data []byte) error {
	s, err := a.current()
	if err != nil {
		return err
	}
	if s.Kind == BSS {
		return fmt.Errorf("BSS accepts only zero reservation")
	}
	if uint64(s.Size)+uint64(len(data)) > MaxSectionSize {
		return fmt.Errorf("section %q exceeds size limit", s.Name)
	}
	s.Data = append(s.Data, data...)
	s.Size += uint32(len(data))
	return nil
}

func (a *assembly) space(op string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("expected %s count", op)
	}
	n, err := strconv.ParseUint(args[0], 0, 32)
	if err != nil {
		return err
	}
	if op == ".zero" {
		return a.reserve(uint32(n))
	}
	s, err := a.current()
	if err != nil {
		return err
	}
	aligned, err := Align(uint64(s.Size), uint32(n))
	if err != nil {
		return err
	}
	if uint32(n) > s.Align {
		s.Align = uint32(n)
	}
	return a.reserve(uint32(aligned) - s.Size)
}

func parseExpression(expr string) (string, int64, error) {
	i := strings.IndexAny(expr, "+-")
	if i < 0 {
		i = len(expr)
	}
	name := strings.TrimSpace(expr[:i])
	if !validIdentifier(name) {
		return "", 0, fmt.Errorf("invalid symbol expression %q", expr)
	}
	if i == len(expr) {
		return name, 0, nil
	}
	number := expr[i:i+1] + strings.TrimSpace(expr[i+1:])
	addend, err := strconv.ParseInt(number, 0, 64)
	if err != nil {
		return "", 0, fmt.Errorf("invalid addend in %q", expr)
	}
	return name, addend, nil
}

func (a *assembly) emitReference(kind RelocKind, expr string) error {
	name, addend, err := parseExpression(expr)
	if err != nil {
		return err
	}
	s, err := a.current()
	if err != nil {
		return err
	}
	start := s.Size
	if err := a.append(make([]byte, kind.Width())); err != nil {
		return err
	}
	a.obj.Relocations = append(a.obj.Relocations, Relocation{
		Section: a.section, Offset: start, Symbol: a.symbol(name), Kind: kind, Addend: addend,
	})
	return nil
}

func unsignedBits(text string, bits int) (uint64, error) {
	if strings.HasPrefix(text, "-") {
		v, err := strconv.ParseInt(text, 0, bits)
		return uint64(v), err
	}
	return strconv.ParseUint(text, 0, bits)
}

func (a *assembly) emitData(op string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s requires operands", op)
	}
	for _, arg := range args {
		switch op {
		case ".abs32", ".abs64", ".pc32":
			if err := a.emitReference(RelocKind(op[1:]), arg); err != nil {
				return err
			}
		case ".byte":
			v, err := unsignedBits(arg, 8)
			if err != nil {
				return err
			}
			if err := a.append([]byte{byte(v)}); err != nil {
				return err
			}
		case ".u32":
			v, err := unsignedBits(arg, 32)
			if err != nil {
				return err
			}
			if err := a.append(binary.LittleEndian.AppendUint32(nil, uint32(v))); err != nil {
				return err
			}
		case ".u64":
			v, err := unsignedBits(arg, 64)
			if err != nil {
				return err
			}
			if err := a.append(binary.LittleEndian.AppendUint64(nil, v)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *assembly) emitInstruction(spec Instruction, operands []string) error {
	s, err := a.current()
	if err != nil {
		return err
	}
	if s.Kind != Code {
		return fmt.Errorf("instruction requires a code section")
	}
	if len(operands) != len(spec.Operands) {
		return fmt.Errorf("%s requires %d operands", spec.Name, len(spec.Operands))
	}
	if err := a.append([]byte{byte(spec.Op)}); err != nil {
		return err
	}
	for i, kind := range spec.Operands {
		if err := a.emitOperand(kind, operands[i]); err != nil {
			return fmt.Errorf("%s operand %d: %w", spec.Name, i+1, err)
		}
	}
	return nil
}

func (a *assembly) emitOperand(kind OperandKind, value string) error {
	switch kind {
	case Reg:
		if !strings.HasPrefix(value, "r") {
			return fmt.Errorf("expected register, got %q", value)
		}
		reg, err := strconv.ParseUint(value[1:], 10, 8)
		if err != nil || reg >= RegisterCount {
			return fmt.Errorf("invalid register %q", value)
		}
		return a.append([]byte{byte(reg)})
	case Immediate:
		if n, err := unsignedBits(value, 64); err == nil {
			return a.append(binary.LittleEndian.AppendUint64(nil, n))
		}
		return a.emitReference(Abs64, value)
	case Displacement:
		if n, err := strconv.ParseInt(value, 0, 64); err == nil {
			if n < math.MinInt32 || n > math.MaxInt32 {
				return fmt.Errorf("displacement exceeds signed 32-bit range")
			}
			return a.append(binary.LittleEndian.AppendUint32(nil, uint32(n)))
		}
		return a.emitReference(PC32, value)
	case Disp8:
		n, err := strconv.ParseInt(value, 0, 8)
		if err != nil {
			return fmt.Errorf("short displacement requires a signed 8-bit integer")
		}
		return a.append([]byte{byte(int8(n))})
	}
	return fmt.Errorf("invalid operand kind")
}

func Disassemble(out io.Writer, start uint64, code []byte) error {
	for len(code) > 0 {
		i, err := DecodeInstruction(code)
		if err != nil {
			return fmt.Errorf("address %#x: %w", start, err)
		}
		width := int(i.Length)
		if _, err := fmt.Fprintf(out, "%016x  %-23x  %s\n", start, code[:width], i.String()); err != nil {
			return err
		}
		code = code[width:]
		start += uint64(width)
	}
	return nil
}
