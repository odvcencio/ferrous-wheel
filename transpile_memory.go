package ferrouswheel

import (
	"fmt"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// arena scratch { body } or arena scratch 1024*1024 { body }
// -> bump allocator with make([]byte, 0, size)
func (t *fwTranspiler) emitArena(n *gotreesitter.Node) string {
	nameNode := t.childByField(n, "name")
	if nameNode == nil {
		return t.text(n)
	}
	name := t.text(nameNode)
	t.needsUnsafe = true

	sizeExpr := "1 << 20"
	if sizeNode := t.childByField(n, "size"); sizeNode != nil {
		sizeExpr = t.emit(sizeNode)
	}

	block := t.findBlock(n)

	doneVar := t.nextTempName("ArenaDone")
	var b strings.Builder
	b.WriteString("{\n")
	fmt.Fprintf(&b, "\t_arenaSize := %s\n", sizeExpr)
	b.WriteString("\tif _arenaSize < 0 {\n\t\tpanic(\"arena size must be >= 0\")\n\t}\n")
	fmt.Fprintf(&b, "\t_arena_%s := make([]byte, 0, _arenaSize)\n", name)
	fmt.Fprintf(&b, "\t_arenaAlloc_%s := func(size int) unsafe.Pointer {\n", name)
	b.WriteString("\t\tif size < 0 {\n\t\t\tpanic(\"arena allocation size must be >= 0\")\n\t\t}\n")
	b.WriteString("\t\tif size == 0 {\n\t\t\treturn nil\n\t\t}\n")
	fmt.Fprintf(&b, "\t\toff := len(_arena_%s)\n", name)
	fmt.Fprintf(&b, "\t\tremaining := cap(_arena_%s) - off\n", name)
	fmt.Fprintf(&b, "\t\tif size > remaining {\n\t\t\tpanic(%q)\n\t\t}\n", "arena "+name+" out of memory")
	fmt.Fprintf(&b, "\t\t_arena_%s = _arena_%s[:off+size]\n", name, name)
	fmt.Fprintf(&b, "\t\treturn unsafe.Pointer(&_arena_%s[off])\n", name)
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "\t_ = _arenaAlloc_%s\n", name)
	fmt.Fprintf(&b, "\t%s := false\n", doneVar)
	fmt.Fprintf(&b, "\tdefer func() { if !%s { _arena_%s = nil } }()\n", doneVar, name)
	fmt.Fprintf(&b, "\t%s\n", block)
	fmt.Fprintf(&b, "\t_arena_%s = nil\n", name)
	fmt.Fprintf(&b, "\t%s = true\n", doneVar)
	b.WriteString("}")
	return b.String()
}

// pin data -> runtime.KeepAlive + SetFinalizer(nil)
func (t *fwTranspiler) emitPin(n *gotreesitter.Node) string {
	nameNode := t.childByField(n, "name")
	if nameNode == nil {
		return t.text(n)
	}
	name := t.text(nameNode)
	t.needsRuntime = true

	var b strings.Builder
	fmt.Fprintf(&b, "_pin_%s := &%s\n", name, name)
	fmt.Fprintf(&b, "runtime.SetFinalizer(_pin_%s, nil)\n", name)
	fmt.Fprintf(&b, "defer runtime.KeepAlive(%s)", name)
	return b.String()
}

// unpin data -> runtime.KeepAlive at this point
func (t *fwTranspiler) emitUnpin(n *gotreesitter.Node) string {
	nameNode := t.childByField(n, "name")
	if nameNode == nil {
		return t.text(n)
	}
	name := t.text(nameNode)
	t.needsRuntime = true

	return fmt.Sprintf("runtime.KeepAlive(%s)", name)
}

// unsafe cast(expr, TargetType) -> helper-backed reinterpretation.
func (t *fwTranspiler) emitUnsafeCast(n *gotreesitter.Node) string {
	expr := t.childByField(n, "expr")
	targetType := t.childByField(n, "target_type")
	if expr == nil || targetType == nil {
		return t.text(n)
	}
	t.needsUnsafe = true
	t.needsUnsafeCast = true

	return fmt.Sprintf("_fwUnsafeCast[%s](%s)", t.emit(targetType), t.emit(expr))
}

// mmap file "data.bin" as data []byte { body }
func (t *fwTranspiler) emitMmap(n *gotreesitter.Node) string {
	pathNode := t.childByField(n, "path")
	nameNode := t.childByField(n, "name")
	typeNode := t.childByField(n, "type")
	if pathNode == nil || nameNode == nil || typeNode == nil {
		return t.text(n)
	}
	t.needsOS = true
	t.needsSyscall = true

	pathStr := t.text(pathNode)
	name := t.text(nameNode)
	block := t.findBlock(n)
	writable := t.childByField(n, "writable") != nil

	fVar := t.nextTempName("MmapFile")
	fiVar := t.nextTempName("MmapInfo")
	errVar := t.nextTempName("MmapErr")
	sizeVar := t.nextTempName("MmapSize")
	closedVar := t.nextTempName("MmapClosed")
	unmappedVar := t.nextTempName("MmapUnmapped")

	var b strings.Builder
	b.WriteString("{\n")
	if writable {
		fmt.Fprintf(&b, "\t%s, %s := os.OpenFile(%s, os.O_RDWR, 0)\n", fVar, errVar, pathStr)
	} else {
		fmt.Fprintf(&b, "\t%s, %s := os.Open(%s)\n", fVar, errVar, pathStr)
	}
	fmt.Fprintf(&b, "\tif %s != nil {\n\t\tpanic(%s)\n\t}\n", errVar, errVar)
	fmt.Fprintf(&b, "\t%s := false\n", closedVar)
	fmt.Fprintf(&b, "\tdefer func() {\n\t\tif !%s {\n\t\t\t_ = %s.Close()\n\t\t}\n\t}()\n", closedVar, fVar)
	fmt.Fprintf(&b, "\t%s, %s := %s.Stat()\n", fiVar, errVar, fVar)
	fmt.Fprintf(&b, "\tif %s != nil {\n\t\tpanic(%s)\n\t}\n", errVar, errVar)
	fmt.Fprintf(&b, "\t%s := %s.Size()\n", sizeVar, fiVar)
	fmt.Fprintf(&b, "\tif %s < 0 {\n\t\tpanic(\"mmap file size must be non-negative\")\n\t}\n", sizeVar)
	fmt.Fprintf(&b, "\tif %s > int64(int(^uint(0)>>1)) {\n\t\tpanic(\"mmap file too large\")\n\t}\n", sizeVar)
	fmt.Fprintf(&b, "\tvar %s []byte\n", name)
	fmt.Fprintf(&b, "\t%s := true\n", unmappedVar)
	fmt.Fprintf(&b, "\tif %s > 0 {\n", sizeVar)
	if writable {
		fmt.Fprintf(&b, "\t\t%s, %s = syscall.Mmap(int(%s.Fd()), 0, int(%s), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)\n", name, errVar, fVar, sizeVar)
	} else {
		fmt.Fprintf(&b, "\t\t%s, %s = syscall.Mmap(int(%s.Fd()), 0, int(%s), syscall.PROT_READ, syscall.MAP_SHARED)\n", name, errVar, fVar, sizeVar)
	}
	fmt.Fprintf(&b, "\t\tif %s != nil {\n\t\t\tpanic(%s)\n\t\t}\n", errVar, errVar)
	fmt.Fprintf(&b, "\t\t%s = false\n", unmappedVar)
	fmt.Fprintf(&b, "\t\tdefer func() {\n\t\t\tif !%s {\n\t\t\t\tif _e := syscall.Munmap(%s); _e != nil {\n\t\t\t\t\tpanic(_e)\n\t\t\t\t}\n\t\t\t}\n\t\t}()\n", unmappedVar, name)
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, "\t%s\n", block)
	fmt.Fprintf(&b, "\tif !%s {\n\t\t%s = true\n\t\tif _e := syscall.Munmap(%s); _e != nil {\n\t\t\tpanic(_e)\n\t\t}\n\t}\n", unmappedVar, unmappedVar, name)
	fmt.Fprintf(&b, "\t%s = true\n", closedVar)
	fmt.Fprintf(&b, "\t_ = %s.Close()\n", fVar)
	b.WriteString("}")
	return b.String()
}

// packed struct Foo { ... } -> pass through with alignment comment
func (t *fwTranspiler) emitPacked(n *gotreesitter.Node) string {
	decl := t.childByField(n, "decl")
	if decl == nil {
		return t.text(n)
	}
	out := "// packed: manual alignment required\n" + t.emit(decl)
	if n.Parent() == nil || n.Parent().Type(t.lang) != "source_file" {
		return out
	}
	name, size, ok := t.packedStructInfo(decl)
	if !ok {
		return out
	}
	t.needsUnsafe = true
	t.needsFmt = true
	return out + fmt.Sprintf(`
func init() {
	if sz := unsafe.Sizeof(%s{}); sz != %d {
		panic(fmt.Sprintf("packed struct %s: expected size %d, got %%d - check field alignment", sz))
	}
}
`, name, size, name, size)
}

func (t *fwTranspiler) packedStructInfo(decl *gotreesitter.Node) (string, int, bool) {
	if decl == nil {
		return "", 0, false
	}
	switch decl.Type(t.lang) {
	case "type_declaration":
		for i := 0; i < int(decl.NamedChildCount()); i++ {
			child := decl.NamedChild(i)
			if child != nil && child.Type(t.lang) == "type_spec" {
				return t.packedStructInfo(child)
			}
		}
	case "type_spec":
		nameNode := t.childByField(decl, "name")
		typeNode := t.childByField(decl, "type")
		if nameNode == nil || typeNode == nil || typeNode.Type(t.lang) != "struct_type" {
			return "", 0, false
		}
		size, ok := t.packedStructSize(typeNode)
		if !ok {
			return "", 0, false
		}
		return t.text(nameNode), size, true
	case "struct_declaration":
		nameNode := t.childByField(decl, "name")
		if nameNode == nil {
			return "", 0, false
		}
		total := 0
		hasField := false
		for i := 0; i < int(decl.NamedChildCount()); i++ {
			field := decl.NamedChild(i)
			if field == nil || field.Type(t.lang) != "struct_field_decl" {
				continue
			}
			typeNode := t.childByField(field, "type")
			if typeNode == nil {
				return "", 0, false
			}
			fieldSize, ok := packedFieldSize(t.text(typeNode))
			if !ok {
				return "", 0, false
			}
			hasField = true
			total += fieldSize
		}
		if !hasField {
			return "", 0, false
		}
		return t.text(nameNode), total, true
	}
	return "", 0, false
}

func (t *fwTranspiler) packedStructSize(structNode *gotreesitter.Node) (int, bool) {
	if structNode == nil {
		return 0, false
	}
	total := 0
	for i := 0; i < int(structNode.NamedChildCount()); i++ {
		child := structNode.NamedChild(i)
		if child == nil || child.Type(t.lang) != "field_declaration_list" {
			continue
		}
		for j := 0; j < int(child.NamedChildCount()); j++ {
			field := child.NamedChild(j)
			if field == nil || field.Type(t.lang) != "field_declaration" {
				continue
			}
			typeNode := t.childByField(field, "type")
			if typeNode == nil {
				return 0, false
			}
			fieldSize, ok := packedFieldSize(t.text(typeNode))
			if !ok {
				return 0, false
			}
			count := 0
			for k := 0; k < int(field.NamedChildCount()); k++ {
				if named := field.NamedChild(k); named != nil && named.Type(t.lang) == "field_identifier" {
					count++
				}
			}
			if count == 0 {
				return 0, false
			}
			total += fieldSize * count
		}
		return total, true
	}
	return 0, false
}

func packedFieldSize(typeName string) (int, bool) {
	switch strings.TrimSpace(typeName) {
	case "bool", "byte", "int8", "uint8":
		return 1, true
	case "int16", "uint16":
		return 2, true
	case "float32", "int32", "rune", "uint32":
		return 4, true
	case "float64", "int64", "uint64":
		return 8, true
	default:
		return 0, false
	}
}

// vectorize for v in items { body } -> for loop with vectorize hint comment
func (t *fwTranspiler) emitVectorize(n *gotreesitter.Node) string {
	varNode := t.childByField(n, "var")
	rangeNode := t.childByField(n, "range")
	if varNode == nil || rangeNode == nil {
		return t.text(n)
	}

	varName := t.text(varNode)
	block := t.findBlock(n)

	if t.nodeType(rangeNode) == "range_expression" {
		start := t.childByField(rangeNode, "start")
		end := t.childByField(rangeNode, "end")
		if start != nil && end != nil {
			loopVar := loopCounterVarName(varName)
			op := rangeUpperOp(rangeNode, t.lang, t.src)
			return fmt.Sprintf("// vectorize: compiler hint\nfor %s := %s; %s %s %s; %s++ %s",
				loopVar, t.emit(start), loopVar, op, t.emit(end), loopVar, block)
		}
	}

	return fmt.Sprintf("// vectorize: compiler hint\nfor _, %s := range %s %s", varName, t.emit(rangeNode), block)
}
