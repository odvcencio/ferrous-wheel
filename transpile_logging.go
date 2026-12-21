package ferrouswheel

import (
	"errors"
	"fmt"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// _fwLevelTrace is defined as a const in the emitted log helper (Task 9).
// It equals slog.LevelDebug - 4. The generated code references the named constant.
var logLevelToSlog = map[string]string{
	"trace": "slog.Log(context.Background(), _fwLevelTrace, ",
	"debug": "slog.Debug(",
	"info":  "slog.Info(",
	"warn":  "slog.Warn(",
	"error": "slog.Error(",
	"fatal": "slog.Error(",
}

func (t *fwTranspiler) emitLogStatement(n *gotreesitter.Node) string {
	levelNode := t.childByField(n, "level")
	if levelNode == nil {
		return t.text(n)
	}
	level := t.text(levelNode)
	slogCall, ok := logLevelToSlog[level]
	if !ok {
		loc := newParseErrorLocation(t.src, levelNode.StartPoint(), fmt.Sprintf("unknown log level %q; use trace, debug, info, warn, error, or fatal", level))
		t.transpileErrors = append(t.transpileErrors, errors.New("parse errors in ferrous-wheel source:\n"+loc.format(t.sourceFile)))
		return ""
	}
	t.needsSlog = true
	t.needsLogHelper = true
	t.needsContext = true

	msgNode := t.childByField(n, "message")
	if msgNode == nil {
		return t.text(n)
	}
	msg := t.emit(msgNode)

	attrs := t.collectLogAttrs(n)

	var b strings.Builder
	if len(attrs) == 0 {
		fmt.Fprintf(&b, "%s%s)", slogCall, msg)
	} else {
		fmt.Fprintf(&b, "%s%s, %s)", slogCall, msg, strings.Join(attrs, ", "))
	}

	if level == "fatal" {
		t.needsOS = true
		b.WriteString("\nos.Exit(1)")
	}

	return b.String()
}

var colorStyleToANSI = map[string]string{
	"red":       "31",
	"green":     "32",
	"yellow":    "33",
	"blue":      "34",
	"magenta":   "35",
	"cyan":      "36",
	"gray":      "90",
	"bold":      "1",
	"dim":       "2",
	"italic":    "3",
	"underline": "4",
}

func (t *fwTranspiler) emitColorCall(n *gotreesitter.Node) string {
	t.needsColorHelper = true
	t.needsFmt = true // generated code uses fmt.Sprint
	t.needsOS = true  // color helper uses os.Stdout.Stat and os.Getenv

	calleeNode := t.childByField(n, "callee")
	styleNode := t.childByField(n, "style")
	valueNode := t.childByField(n, "value")
	if (calleeNode == nil && styleNode == nil) || valueNode == nil {
		return t.text(n)
	}

	var style string
	if calleeNode != nil {
		style = strings.TrimPrefix(t.text(calleeNode), "color.")
	} else {
		style = t.text(styleNode)
	}
	code := colorStyleToANSI[style]
	val := t.emit(valueNode)

	return fmt.Sprintf("_fwcolor(%q, fmt.Sprint(%s))", code, val)
}

func (t *fwTranspiler) emitLogWithBlock(n *gotreesitter.Node) string {
	if n == nil || n.ChildCount() == 0 || t.text(n.Child(0)) != "with" {
		return t.emitDefault(n)
	}
	t.needsSlog = true
	t.needsLogHelper = true // defines _fwLevelTrace const
	t.needsContext = true
	t.needsTime = true

	attrs := t.collectLogAttrs(n)
	block := t.findBlock(n)
	prevVar := t.nextTempName("WithPrev")
	doneVar := t.nextTempName("WithDone")
	startVar := t.nextTempName("WithStart")

	var b strings.Builder
	b.WriteString("{\n")

	// Save previous logger, push scoped logger
	fmt.Fprintf(&b, "\t%s := slog.Default()\n", prevVar)
	fmt.Fprintf(&b, "\t%s := false\n", doneVar)
	fmt.Fprintf(&b, "\tdefer func() {\n\t\tif !%s {\n\t\t\tslog.SetDefault(%s)\n\t\t}\n\t}()\n", doneVar, prevVar)
	if len(attrs) > 0 {
		fmt.Fprintf(&b, "\tslog.SetDefault(slog.Default().With(%s))\n", strings.Join(attrs, ", "))
	}

	// Trace-level entry span
	fmt.Fprintf(&b, "\tslog.Log(context.Background(), _fwLevelTrace, \"▶ enter\")\n")
	fmt.Fprintf(&b, "\t%s := time.Now()\n", startVar)

	// Body
	fmt.Fprintf(&b, "\t%s\n", block)

	// Trace-level exit span with duration
	fmt.Fprintf(&b, "\tslog.Log(context.Background(), _fwLevelTrace, \"◀ exit\", \"duration\", time.Since(%s))\n", startVar)

	// Restore previous logger once on normal exit so later slog.SetDefault calls are not clobbered at function exit.
	fmt.Fprintf(&b, "\tslog.SetDefault(%s)\n", prevVar)
	fmt.Fprintf(&b, "\t%s = true\n", doneVar)
	b.WriteString("}")

	return b.String()
}

func (t *fwTranspiler) emitLogTimeBlock(n *gotreesitter.Node) string {
	if n == nil || n.ChildCount() == 0 || t.text(n.Child(0)) != "time" {
		return t.emitDefault(n)
	}
	nameNode := t.childByField(n, "name")
	if nameNode == nil {
		return t.emitDefault(n)
	}
	t.needsSlog = true
	t.needsLogHelper = true
	t.needsTime = true
	t.needsTimeBlock = true

	name := t.emit(nameNode)
	id := t.timeBlockCounter
	t.timeBlockCounter++
	nameVar := fmt.Sprintf("_fwTimeName%d", id)
	doneVar := fmt.Sprintf("_fwTimeDone%d", id)
	startVar := fmt.Sprintf("_fwTimeStart%d", id)

	attrs := t.collectLogAttrs(n)
	block := t.findBlock(n)

	var b strings.Builder
	b.WriteString("{\n")
	fmt.Fprintf(&b, "\t%s := %s\n", nameVar, name)

	// Entry line: ⏱ name
	if len(attrs) > 0 {
		fmt.Fprintf(&b, "\tslog.Info(_fwlogTreePrefix()+\"⏱ \"+%s, %s)\n", nameVar, strings.Join(attrs, ", "))
	} else {
		fmt.Fprintf(&b, "\tslog.Info(_fwlogTreePrefix()+\"⏱ \"+%s)\n", nameVar)
	}
	b.WriteString("\t_fwlogDepth.Add(1)\n")
	fmt.Fprintf(&b, "\t%s := false\n", doneVar)
	fmt.Fprintf(&b, "\tdefer func() {\n\t\tif !%s {\n\t\t\t_fwlogDepth.Add(-1)\n\t\t}\n\t}()\n", doneVar)
	fmt.Fprintf(&b, "\t%s := time.Now()\n", startVar)

	// Body
	fmt.Fprintf(&b, "\t%s\n", block)

	// Exit line: name + duration
	fmt.Fprintf(&b, "\tslog.Info(_fwlogTreeClose()+%s, \"duration\", time.Since(%s))\n", nameVar, startVar)
	b.WriteString("\t_fwlogDepth.Add(-1)\n")
	fmt.Fprintf(&b, "\t%s = true\n", doneVar)
	b.WriteString("}")

	return b.String()
}

func (t *fwTranspiler) emitLogConfig(n *gotreesitter.Node) string {
	t.needsSlog = true
	t.needsLogHelper = true

	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if t.nodeType(child) != "log_config_option" {
			continue
		}
		keyNode := t.childByField(child, "key")
		if keyNode == nil {
			continue
		}
		key := t.text(keyNode)

		valNode := t.childByField(child, "value")
		if valNode == nil {
			continue
		}
		// valNode is a log_config_enum_value node; extract the "name" field
		nameNode := t.childByField(valNode, "name")
		if nameNode == nil {
			continue
		}
		val := t.text(nameNode)

		switch key {
		case "level":
			switch val {
			case "trace", "debug", "info", "warn", "error":
				t.logConfigLevel = val
			default:
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("log.config!: invalid level .%s (expected .trace, .debug, .info, .warn, or .error)", val))
			}
		case "format":
			switch val {
			case "pretty", "json":
				t.logConfigFormat = val
			default:
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("log.config!: invalid format .%s (expected .pretty or .json)", val))
			}
		case "time":
			switch val {
			case "relative", "wall", "none":
				t.logConfigTime = val
			default:
				t.transpileErrors = append(t.transpileErrors, fmt.Errorf("log.config!: invalid time .%s (expected .relative, .wall, or .none)", val))
			}
		default:
			t.transpileErrors = append(t.transpileErrors, fmt.Errorf("log.config!: unknown option %q (expected level, format, or time)", key))
		}
	}
	return "" // config is consumed at init-time, no inline code
}

func (t *fwTranspiler) buildLogHelper() string {
	// Determine defaults from log.config! or fallback
	level := "slog.LevelInfo"
	if t.logConfigLevel != "" {
		switch t.logConfigLevel {
		case "trace":
			level = "_fwLevelTrace"
		case "debug":
			level = "slog.LevelDebug"
		case "info":
			level = "slog.LevelInfo"
		case "warn":
			level = "slog.LevelWarn"
		case "error":
			level = "slog.LevelError"
		}
	}

	format := "pretty"
	if t.logConfigFormat != "" {
		format = t.logConfigFormat
	}
	timeMode := "relative"
	if t.logConfigTime != "" {
		timeMode = t.logConfigTime
	}

	// Set import flags needed by the helper
	t.needsFmt = true
	t.needsOS = true
	t.needsTime = true
	t.needsSlog = true
	t.needsContext = true

	return fmt.Sprintf(fwlogHelperTemplate, level, format, timeMode)
}

func (t *fwTranspiler) collectLogAttrs(n *gotreesitter.Node) []string {
	var attrs []string
	for i := 0; i < int(n.NamedChildCount()); i++ {
		child := n.NamedChild(i)
		if t.nodeType(child) != "log_attr" {
			continue
		}
		keyNode := t.childByField(child, "key")
		valNode := t.childByField(child, "value")
		bareNode := t.childByField(child, "bare")

		if bareNode != nil {
			name := t.text(bareNode)
			attrs = append(attrs, fmt.Sprintf("%q, %s", name, name))
		} else if keyNode != nil && valNode != nil {
			key := t.text(keyNode)
			val := t.emit(valNode)
			attrs = append(attrs, fmt.Sprintf("%q, %s", key, val))
		}
	}
	return attrs
}
