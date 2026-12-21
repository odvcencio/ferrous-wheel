package ferrouswheel

// Grammar extends Go with Rust-inspired syntax sugar.
// File extension: .fw
//
// Features:
//
//	enum Color { Red, Green, Blue(int) }       -> struct + const + constructors
//	match color { Red => ..., Blue(n) => ... } -> switch
//	match x { n if n > 0 => "pos" }           -> switch with guard clauses
//	val := try doSomething()                   -> if err != nil { return ..., err }
//	obj?.field                                 -> nil check + field access
//	val ?? default                             -> if val != nil { ... } else { default }
//	let x = 1                                  -> x := 1
//	let (a, b) = f()                           -> a, b := f()
//	cond ? trueVal : falseVal                  -> IIFE ternary
//	fn(x) x * 2                               -> func(x) { return x * 2 }
//	Result[T] / Option[T]                      -> auto-injected generic types
//	derive Stringer for Color                  -> auto-generate interface impls
//	if let x = expr { ... }                    -> pattern destructuring
//	for i in 0..10 { }                         -> range-based for loops
//	f"hello {name}"                            -> fmt.Sprintf interpolation
//	guard cond else return err                 -> early return
//	defer! f.Close()                           -> error-capturing defer
//	impl Type { func ... }                       -> method grouping
//	unless cond { }                            -> negated if
//	until cond { }                             -> negated for
//	repeat 5 { }                               -> counted loop
//	[x*2 for x in items if x > 0]             -> slice comprehension
//	swap(a, b)                                 -> tuple swap
func Grammar() *GrammarType {
	return ExtendGrammar("ferrous_wheel", GoGrammar(), func(g *GrammarType) {

		// --- shebang + source_file ---
		// Allows #!/usr/bin/env ferrous-wheel on line 1 for executable scripts,
		// plus statement-level scripting without package/func main boilerplate.
		g.Define("shebang", Token(Pat(`#![^\n]*`)))

		g.Define("source_file", Seq(
			Optional(Sym("shebang")),
			Repeat(Choice(
				Seq(Sym("_statement"), Choice(Pat(`\n`), Str(";"), Str("\x00"))),
				Seq(Sym("_top_level_declaration"), Choice(Pat(`\n`), Str(";"), Str("\x00"))),
			)),
			Choice(Sym("_top_level_declaration"), Sym("_statement"), Blank()),
		))

		// --- enum declaration ---
		// enum Color { Red, Green, Blue(int) }
		g.Define("enum_variant", Choice(
			// Variant with payload types: Blue(int)
			PrecDynamic(10, Seq(
				Field("name", Sym("identifier")),
				Str("("),
				CommaSep1(Sym("_type")),
				Str(")"),
			)),
			// Simple variant: Red
			Field("name", Sym("identifier")),
		))

		g.Define("struct_field_decl", Seq(
			Field("name", Sym("identifier")),
			Str(":"),
			Field("type", Sym("_type")),
			Optional(Field("tag", Sym("_string_literal"))),
			Optional(Seq(Str("where"), Field("where", Sym("_expression")))),
		))

		g.Define("struct_invariant", Seq(
			Str("invariant"),
			Field("cond", Sym("_expression")),
		))

		g.Define("_struct_member", Choice(
			Sym("struct_invariant"),
			Sym("struct_field_decl"),
		))

		g.Define("struct_declaration", Seq(
			Str("struct"),
			Field("name", Sym("identifier")),
			Optional(Field("type_parameters", Sym("type_parameter_list"))),
			Str("{"),
			Optional(Seq(
				Sym("_struct_member"),
				Repeat(Seq(
					Choice(Pat(`\n`), Str(";"), Str(","), Str("\x00")),
					Sym("_struct_member"),
				)),
				Optional(Choice(Pat(`\n`), Str(";"), Str(","), Str("\x00"))),
			)),
			Str("}"),
		))

		g.Define("enum_declaration", Seq(
			Str("enum"),
			Field("name", Sym("identifier")),
			Optional(Field("type_parameters", Sym("type_parameter_list"))),
			Str("{"),
			CommaSep1(Sym("enum_variant")),
			Optional(Str(",")), // trailing comma
			Str("}"),
		))

		// --- ternary expression ---
		// cond ? trueVal : falseVal
		// PrecRight(2) binds looser than Go binary operators (scaled to 4..12) so
		// comparisons stay inside the condition while beating statement-list/expr-list (0).
		g.Define("ternary_expression", PrecRight(2, Seq(
			Field("condition", Sym("_expression")),
			Str("?"),
			Field("consequence", Sym("_expression")),
			Str(":"),
			Field("alternative", Sym("_expression")),
		)))

		// --- match expression ---
		// match expr { Pattern => body, ... }
		// Match arms support optional guard clauses: pattern if guard => body
		g.Define("match_arm", Seq(
			Field("pattern", Sym("_expression")),
			Optional(Seq(Str("if"), Field("guard", Sym("_expression")))),
			Str("=>"),
			Field("body", Choice(Sym("block"), Sym("_expression"))),
		))

		g.Define("match_expression", PrecDynamic(15, Seq(
			Str("match"),
			Field("subject", Sym("_expression")),
			Str("{"),
			Optional(Seq(
				Sym("match_arm"),
				Repeat(Seq(
					Choice(Str(","), Pat(`\n`), Str(";"), Str("\x00")),
					Sym("match_arm"),
				)),
				Optional(Choice(Str(","), Pat(`\n`), Str(";"), Str("\x00"))),
			)),
			Str("}"),
		)))

		// --- null coalescing: expr ?? default ---
		// PrecLeft(2) puts it below most Go operators but above logical OR.
		// The ?? operator is a named token rule to ensure it matches as a
		// single 2-char token and doesn't get split into two ? tokens.
		//
		// Prec(11,...) inside Token gives this a DFA priority of -11000, which is
		// better (lower) than ImmToken(Str("?"))'s -10000 priority. This ensures
		// the DFA keeps the transition from the ? accept state into the ?? path,
		// so that ?? is always matched as a single token rather than two ? tokens.
		g.Define("_fw_null_coalesce_op", Token(Prec(11, Seq(Str("?"), Str("?")))))

		g.Define("null_coalesce", PrecLeft(6,
			Seq(
				Field("left", Sym("_expression")),
				Alias(Sym("_fw_null_coalesce_op"), "??", false),
				Field("right", Sym("_expression")),
			),
		))

		// --- safe navigation: expr?.field ---
		// ImmToken ensures ?. is treated as a single immediate token attached
		// to the preceding expression without whitespace.
		// PrecLeft(18) binds tighter than Go's postfix/call operators (scaled to 16).
		g.Define("safe_navigation", PrecLeft(18,
			Seq(
				Field("object", Sym("_expression")),
				ImmToken(Str("?.")),
				Field("field", Sym("identifier")),
			),
		))

		// --- error propagation: try expr ---
		// Uses try prefix instead of ? suffix to avoid DFA conflict with ??
		// try doSomething()  ->  if err != nil { return ..., err }
		g.Define("error_propagation", PrecDynamic(-1,
			Seq(
				Str("try"),
				Field("expr", Sym("_expression")),
			),
		))

		// --- postfix error propagation: expr? ---
		// Postfix ? strips the error from (T, error) and propagates on error.
		// Uses the bare Str("?") to share the token with the ternary operator,
		// relying on GLR conflict resolution rather than ImmToken.
		// _fw_null_coalesce_op uses Token(Prec(11,...)) with priority -11000,
		// which is better than Str("?") priority 0, so ?? is always preferred
		// over two ? tokens by the DFA maximal-munch rule.
		// Static precedence 0 lets higher-precedence expressions (binary ops,
		// safe_navigation, calls) reduce before `?` and ties with shifting the
		// consequence expression of ternary_expression after `?`, so GLR keeps
		// both branches alive until `:` or statement end disambiguates them.
		g.Define("postfix_try", PrecDynamic(-1, Seq(
			Field("expr", Sym("_expression")),
			Str("?"),
		)))

		// --- let binding: let x = expr  or  let x: int = expr  or  let mut x = expr ---
		g.Define("let_declaration", Seq(
			Str("let"),
			Optional(Field("mutable", Alias(Str("mut"), `"mut"`, true))),
			Field("name", Sym("identifier")),
			Optional(Seq(Str(":"), Field("type_annotation", Sym("_type")))),
			Str("="),
			Field("value", Sym("_expression")),
		))

		// --- let typed binding: name or name: Type (for multi-declarations) ---
		g.Define("let_typed_binding", Seq(
			Field("name", Sym("identifier")),
			Optional(Seq(Str(":"), Field("type", Sym("_type")))),
		))

		// --- let multi-assignment: let (a, b) = f()  or  let (a: int, b: string) = f()  or  let mut (a, b) = f() ---
		// Transpiles to: a, b := f()
		g.Define("let_multi_declaration", Seq(
			Str("let"),
			Optional(Field("mutable", Alias(Str("mut"), `"mut"`, true))),
			Str("("),
			CommaSep1(Choice(Sym("let_typed_binding"), Sym("identifier"))),
			Str(")"),
			Str("="),
			Field("value", Sym("_expression")),
		))

		// --- let destructuring: struct fields and slice elements ---
		// let { host, port: p } = cfg
		g.Define("let_struct_field", Seq(
			Field("field", Sym("identifier")),
			Optional(Seq(Str(":"), Field("alias", Sym("identifier")))),
		))

		g.Define("let_struct_declaration", Seq(
			Str("let"),
			Optional(Field("mutable", Alias(Str("mut"), `"mut"`, true))),
			Str("{"),
			CommaSep1(Sym("let_struct_field")),
			Optional(Str(",")),
			Str("}"),
			Str("="),
			Field("value", Sym("_expression")),
		))

		// let [head, ...tail] = items
		g.Define("let_slice_rest", Seq(
			Str("..."),
			Field("name", Sym("identifier")),
		))

		g.Define("let_slice_declaration", Seq(
			Str("let"),
			Optional(Field("mutable", Alias(Str("mut"), `"mut"`, true))),
			Str("["),
			CommaSep1(Choice(Sym("let_slice_rest"), Sym("identifier"))),
			Optional(Str(",")),
			Str("]"),
			Str("="),
			Field("value", Sym("_expression")),
		))

		// --- lambda typed param: name: Type ---
		g.Define("lambda_typed_param", Seq(
			Field("name", Sym("identifier")),
			Str(":"),
			Field("type", Sym("_type")),
		))

		// --- lambda: fn(params) [-> ret] (body | => body) ---
		// Uses fn keyword to avoid conflict with bitwise OR operator |.
		// Supports 0-arg fn() 42, fn(x) => x * 2, fn(x: int) -> int { return x * 2 }
		g.Define("lambda_params", Seq(
			Str("("),
			Optional(Seq(
				CommaSep1(Choice(Sym("lambda_typed_param"), Sym("identifier"))),
				Optional(Str(",")),
			)),
			Str(")"),
		))

		// _lambda_body is a thin wrapper giving the lambda body precedence 2
		// (tighter than pipeline_expression at 1, looser than `or`/binary ops >= 3)
		// so operators bind inside the body while pipelines chain after it.
		g.Define("_lambda_body", PrecRight(2, Sym("_expression")))

		// Token for -> to prevent splitting into - and >
		g.Define("_fw_arrow_op", Token(Seq(Str("-"), Str(">"))))

		g.Define("lambda_expression", PrecRight(-1, Seq(
			Str("fn"),
			Field("params", Sym("lambda_params")),
			Optional(Seq(Alias(Sym("_fw_arrow_op"), "->", false), Field("return_type", Sym("_type")))),
			Choice(
				Field("body", Sym("block")),
				Seq(Str("=>"), Field("body", Choice(Sym("block"), Sym("_lambda_body")))),
				Field("body", Sym("_lambda_body")),
			),
		)))

		// --- fn declaration & named arguments ---
		// fn greet(name: string = "world") -> string => f"hello, {name}"
		// fn main { ... }
		g.Define("fn_typed_param", Seq(
			Field("name", Sym("identifier")),
			Str(":"),
			Optional(Field("variadic", Str("..."))),
			Field("type", Sym("_type")),
			Optional(Seq(Str("="), Field("default", Sym("_expression")))),
		))

		g.Define("fn_mut_self_param", Seq(
			Field("mutable", Alias(Str("mut"), `"mut"`, true)),
			Field("name", Sym("identifier")),
		))

		g.Define("fn_go_param", Seq(
			Sym("parameter_declaration"),
			Optional(Seq(Str("="), Field("default", Sym("_expression")))),
		))

		g.Define("fn_parameter", Choice(
			Sym("fn_typed_param"),
			Sym("fn_mut_self_param"),
			Sym("fn_go_param"),
			Sym("variadic_parameter_declaration"),
		))

		g.Define("fn_parameter_list", Seq(
			Str("("),
			Optional(Seq(
				CommaSep1(Sym("fn_parameter")),
				Optional(Str(",")),
			)),
			Str(")"),
		))

		g.Define("fn_cache_opt", Choice(
			Seq(Field("key", Sym("identifier")), Str(":"), Field("value", Sym("_expression"))),
			Field("flag", Sym("identifier")),
		))

		g.Define("fn_cache_modifier", Choice(
			Field("memo", Str("memo")),
			Seq(
				Field("cached", Str("cached")),
				Optional(Seq(
					Str("("),
					CommaSep1(Sym("fn_cache_opt")),
					Optional(Str(",")),
					Str(")"),
				)),
			),
		))

		g.Define("requires_clause", Seq(
			Str("requires"),
			Field("cond", Sym("_expression")),
		))

		g.Define("ensures_clause", Seq(
			Str("ensures"),
			Field("cond", Sym("_expression")),
		))

		g.Define("decreases_clause", Seq(
			Str("decreases"),
			Field("measure", Sym("_expression")),
		))

		g.Define("fn_contract", Repeat1(Choice(
			Sym("requires_clause"),
			Sym("ensures_clause"),
			Sym("decreases_clause"),
		)))

		g.Define("fn_declaration", PrecRight(1, Seq(
			Optional(Field("cache", Sym("fn_cache_modifier"))),
			Optional(Field("locked", Str("locked"))),
			Str("fn"),
			Field("name", Sym("identifier")),
			Field("type_parameters", Optional(Sym("type_parameter_list"))),
			Choice(
				Seq(
					Field("parameters", Sym("fn_parameter_list")),
					Optional(Choice(
						Seq(Alias(Sym("_fw_arrow_op"), "->", false), Field("result", Choice(Sym("parameter_list"), Sym("_simple_type")))),
						Field("result", Choice(Sym("parameter_list"), Sym("_simple_type"))),
					)),
				),
				Optional(Seq(
					Alias(Sym("_fw_arrow_op"), "->", false),
					Field("result", Choice(Sym("parameter_list"), Sym("_simple_type"))),
				)),
			),
			Optional(Field("contract", Sym("fn_contract"))),
			Choice(
				Field("body", Sym("block")),
				Seq(Str("=>"), Field("body", Choice(Sym("block"), Sym("_lambda_body")))),
			),
		)))

		g.Define("theorem_declaration", Seq(
			Str("theorem"),
			Field("name", Sym("identifier")),
			Optional(Field("parameters", Sym("fn_parameter_list"))),
			Optional(Field("requires", Repeat1(Sym("requires_clause")))),
			Str("proves"),
			Field("goal", Sym("_expression")),
			Optional(Seq(Str("by"), Field("tactic", Choice(Sym("identifier"), Sym("block"))))),
		))

		g.Define("schema_col_opt", Choice(
			Seq(Field("key", Sym("identifier")), Str(":"), Field("value", Sym("_expression"))),
			Field("flag", Sym("identifier")),
		))

		g.Define("schema_column", Seq(
			Field("name", Sym("identifier")),
			Str(":"),
			Field("type", Sym("_type")),
			Repeat(Seq(Str(","), Sym("schema_col_opt"))),
		))

		g.Define("schema_table", Seq(
			Field("kind", Sym("identifier")),
			Field("name", Sym("identifier")),
			Str("{"),
			Repeat(Sym("schema_column")),
			Str("}"),
		))

		g.Define("schema_block", Seq(
			Str("schema!"),
			Str("{"),
			Repeat1(Sym("schema_table")),
			Str("}"),
		))

		g.Define("component_declaration", PrecRight(1, Seq(
			Field("kind", Choice(Str("component"), Str("island"))),
			Field("name", Sym("identifier")),
			Optional(Field("parameters", Sym("fn_parameter_list"))),
			Choice(
				Field("body", Sym("block")),
				Seq(Str("=>"), Field("body", Choice(Sym("block"), Sym("_lambda_body")))),
			),
		)))

		// Named arguments inside call expressions: connect(port: 8080)
		g.Define("named_argument", Seq(
			Field("name", Sym("identifier")),
			Str(":"),
			Field("value", Sym("_expression")),
		))

		g.Define("argument_list", Seq(
			Str("("),
			Optional(Seq(
				CommaSep1(Choice(
					Sym("named_argument"),
					Sym("_expression"),
					Sym("variadic_argument"),
				)),
				Optional(Str(",")),
			)),
			Str(")"),
		))

		// --- derive declaration ---
		// derive Stringer for Color
		g.Define("derive_declaration", Seq(
			Str("derive"),
			Field("trait", Sym("identifier")),
			Str("for"),
			Field("type", Choice(Sym("generic_type"), Sym("identifier"))),
		))

		// --- if let statement ---
		// if let x = expr { body } else { body }
		// if let Some(v) = opt { body } / if let Ok(v) = res { body } / if let Blue(n) = color { body }
		g.Define("if_let_variant", Seq(
			Field("variant", Sym("identifier")),
			Str("("),
			CommaSep1(Field("binding", Sym("identifier"))),
			Str(")"),
		))

		g.Define("if_let_statement", Seq(
			Str("if"),
			Str("let"),
			Field("pattern", Choice(Sym("if_let_variant"), Sym("identifier"))),
			Str("="),
			Field("value", Sym("_expression")),
			Sym("block"),
			Optional(Seq(Str("else"), Sym("block"))),
		))

		// Scale Go's expression precedences (1..7 -> 4..16) so every infix/postfix
		// FW operator stays strictly positive (> expression_list prec 0) while
		// giving range (9) clean separation between + (10) and == / in (8).
		for _, exprRule := range []string{
			"binary_expression",
			"unary_expression",
			"call_expression",
			"selector_expression",
			"index_expression",
			"slice_expression",
			"type_assertion_expression",
		} {
			if r, ok := g.Rules[exprRule]; ok {
				g.Define(exprRule, scaleExprPrecedence(r))
			}
		}

		// --- range expression ---
		// 0..10 (half-open) and 0..=10 (inclusive)
		// Use Token for ".."/"..=" to avoid conflict with Go's "." selector and float parsing.
		g.Define("_fw_range_op", Token(Seq(Str("."), Str("."))))
		g.Define("_fw_range_inclusive_op", Token(Prec(11, Seq(Str("."), Str("."), Str("=")))))

		g.Define("range_expression", PrecLeft(9, Seq(
			Field("start", Sym("_expression")),
			Choice(
				Alias(Sym("_fw_range_op"), "..", false),
				Alias(Sym("_fw_range_inclusive_op"), "..=", false),
			),
			Field("end", Sym("_expression")),
		)))

		// --- membership expression ---
		// x in container  /  x !in container
		g.Define("_fw_not_in_op", Token(Prec(11, Seq(Str("!"), Str("in")))))
		g.Define("in_expression", PrecLeft(8, Seq(
			Field("elem", Sym("_expression")),
			Choice(
				Str("in"),
				Alias(Sym("_fw_not_in_op"), "!in", false),
			),
			Field("container", Sym("_expression")),
		)))

		// --- inline error fallback: expr or fallback / expr or err => handler ---
		g.Define("error_or_handler", Seq(
			Field("err", Sym("identifier")),
			Str("=>"),
			Field("body", Choice(Sym("block"), Sym("_expression"))),
		))

		g.Define("error_or_expression", PrecRight(3, Seq(
			Field("expr", Sym("_expression")),
			Str("or"),
			Field("fallback", Choice(
				Sym("error_or_handler"),
				Sym("block"),
				Sym("return_statement"),
				Sym("break_statement"),
				Sym("continue_statement"),
				Sym("_expression"),
			)),
		)))

		// --- float_literal override: forbid the bare "digits." form ---
		//
		// Go's grammar allows a float literal to end right after the decimal
		// point with nothing else following (e.g. `1.` is a valid Go
		// float64 literal). That collides with the range operator above:
		// the lexer uses longest-match-wins, so `0..10` tokenizes as
		// float_literal("0.") + "."(selector) + int_literal("10") instead
		// of int_literal("0") + range_op("..") + int_literal("10"), because
		// "0." (2 bytes) is a longer match than bare "0" (1 byte) and wins
		// before the parser ever gets a chance to prefer the range
		// operator. This lexer is greedy/local (no external-scanner
		// lookahead across the second "."), so the ambiguity can't be
		// resolved by grammar/parser precedence alone.
		//
		// Real-world precedent: Rust and Kotlin's grammars both require at
		// least one fraction digit or an explicit exponent for a
		// trailing-dot float to be lexically valid, specifically to avoid
		// this exact clash with range syntax. We adopt the same rule: FW
		// floats may still end in "." followed by an exponent (`1.e10`) or
		// have fraction digits (`1.5`), but a lone trailing dot with
		// nothing after it no longer lexes as a float — so `0..10` and
		// `for i in 0..10` parse without a space. This is the only piece
		// of Go float syntax ferrous-wheel gives up; see README.
		if fixed, ok := restrictBareTrailingDotFloat(g.Rules["float_literal"]); ok {
			g.Define("float_literal", fixed)
		}

		g.Define("loop_invariant_clause", Seq(
			Str("invariant"),
			Field("cond", Sym("_expression")),
		))

		g.Define("invariant_statement", Seq(
			Str("invariant"),
			Field("cond", Sym("_expression")),
		))

		// --- for in statement (single variable) ---
		// for v in iterable { body }
		g.Define("for_in_statement", Prec(10, Seq(
			Str("for"),
			Field("var", Sym("identifier")),
			Str("in"),
			Field("iterable", Sym("_expression")),
			Optional(Field("invariant", Sym("loop_invariant_clause"))),
			Sym("block"),
		)))

		// --- for in with index ---
		// for i, v in iterable { body }
		g.Define("for_in_index_statement", Seq(
			Str("for"),
			Field("index", Sym("identifier")),
			Str(","),
			Field("var", Sym("identifier")),
			Str("in"),
			Field("iterable", Sym("_expression")),
			Optional(Field("invariant", Sym("loop_invariant_clause"))),
			Sym("block"),
		))

		// --- f-string ---
		// f"hello {name}, you are {age} years old"
		// f`raw multiline {expr} with "quotes"`
		// Supports escaped quotes, {{ / }} literal braces, and nested quotes/braces in {...}.
		fInterpStr := Seq(Str(`"`), Repeat(Choice(Pat(`[^"\n\\]+`), Pat(`\\[^\n]`))), Str(`"`))
		fInterpRaw := Seq(Str("`"), Pat("[^`]*"), Str("`"))
		fDqNested := Seq(
			Str("{"),
			Repeat(Choice(
				Pat("[^\"{}\x60\\\\\\n]+"),
				Pat(`\\[^\n]`),
				fInterpStr,
				fInterpRaw,
			)),
			Str("}"),
		)
		fDqInterp := Seq(
			Str("{"),
			Repeat(Choice(
				Pat("[^\"{}\x60\\\\\\n]+"),
				Pat(`\\[^\n]`),
				fInterpStr,
				fInterpRaw,
				fDqNested,
			)),
			Str("}"),
		)
		fDqPart := Choice(
			Pat(`[^"\\{}\n]+`),
			Pat(`\\[^\n]`),
			Seq(Str("{"), Str("{")),
			Seq(Str("}"), Str("}")),
			fDqInterp,
		)
		fRawNested := Seq(
			Str("{"),
			Repeat(Choice(
				Pat("[^\"{}\x60\\\\]+"),
				Pat(`\\.`),
				fInterpStr,
			)),
			Str("}"),
		)
		fRawInterp := Seq(
			Str("{"),
			Repeat(Choice(
				Pat("[^\"{}\x60\\\\]+"),
				Pat(`\\.`),
				fInterpStr,
				fRawNested,
			)),
			Str("}"),
		)
		fRawPart := Choice(
			Pat("[^`{}]+"),
			Seq(Str("{"), Str("{")),
			Seq(Str("}"), Str("}")),
			fRawInterp,
		)
		g.Define("fstring", Token(Choice(
			Seq(Str(`f"`), Repeat(fDqPart), Str(`"`)),
			Seq(Str("f`"), Repeat(fRawPart), Str("`")),
		)))

		// --- argv-safe command expression ---
		// $`git -C {dir} status --porcelain` or $"echo {msg}"
		// Tokenized into discrete argv elements (no /bin/sh shell expansion).
		g.Define("shell_command", Token(Choice(
			Seq(Str(`$"`), Repeat(fDqPart), Str(`"`)),
			Seq(Str("$`"), Repeat(fRawPart), Str("`")),
		)))

		// --- duration literal: 250ms, 5s, 1.5m, 2h, 7d ---
		g.Define("duration_literal", Token(Prec(12, Pat(`[0-9][0-9_]*(\.[0-9][0-9_]*)?(ns|us|µs|ms|s|m|h|d)`))))

		// --- byte-size literal: 64KB, 16MB, 2GB, 4MiB ---
		// Require [1-9]... or fractional 0.x... for bare `B` so Go's binary literal `0B101` is never split into `0B` + `101`.
		g.Define("size_literal", Token(Prec(12, Pat(`([1-9][0-9_]*(\.[0-9][0-9_]*)?|0\.[0-9][0-9_]*)(KiB|MiB|GiB|TiB|KB|MB|GB|TB|B)|0(KiB|MiB|GiB|TiB|KB|MB|GB|TB)`))))

		// --- compiled regex literal: r`\d+` ---
		g.Define("regex_literal", Token(Seq(Str("r`"), Pat("[^`]*"), Str("`"))))

		// --- embedded polyglot DSLs: sql`...`, gsx`...`, selena`...`, elio`...` ---
		g.Define("sql_query", Token(Choice(
			Seq(Str("sql`"), Pat("[^`]*"), Str("`")),
			Seq(Str(`sql"`), Repeat(fDqPart), Str(`"`)),
		)))
		g.Define("gsx_template", Token(Seq(Str("gsx`"), Pat("[^`]*"), Str("`"))))
		g.Define("selena_shader", Token(Seq(Str("selena`"), Pat("[^`]*"), Str("`"))))
		g.Define("elio_kernel", Token(Seq(Str("elio`"), Pat("[^`]*"), Str("`"))))

		// --- guard statement ---
		// guard cond else return err
		g.Define("guard_statement", Seq(
			Str("guard"),
			Field("condition", Sym("_expression")),
			Str("else"),
			Field("body", Choice(Sym("block"), Sym("_statement"))),
		))

		// --- guard let statement ---
		// guard let x = expr else return err
		// guard let Some(v) = opt where v > 0 else return c.NotFound(...)
		// guard let mut Ok(v) = res else { ... }
		g.Define("guard_let_statement", Seq(
			Str("guard"),
			Str("let"),
			Optional(Field("mutable", Alias(Str("mut"), `"mut"`, true))),
			Field("pattern", Choice(Sym("if_let_variant"), Sym("identifier"))),
			Str("="),
			Field("value", Sym("_expression")),
			Optional(Seq(Str("where"), Field("where", Sym("_expression")))),
			Str("else"),
			Field("body", Choice(Sym("block"), Sym("_statement"))),
		))

		// --- defer! error-capturing defer ---
		// defer! f.Close()
		g.Define("defer_bang", Token(Seq(Str("defer"), Str("!"))))

		g.Define("defer_error", Seq(
			Sym("defer_bang"),
			Field("expr", Sym("_expression")),
		))

		// --- impl block ---
		// impl Type { func methods... }
		// Allow named function_declaration items alongside statements inside
		// the impl body (aliased to block/statement_list so downstream passes
		// and validateImplBodies see the same node kinds while methods parse
		// without ERROR nodes).
		g.Define("_impl_item", Choice(
			Sym("function_declaration"),
			Sym("fn_declaration"),
			Sym("_statement"),
		))
		g.Define("_impl_statement_list", Seq(
			Sym("_impl_item"),
			Repeat(Seq(
				Choice(Pat(`\n`), Str(";"), Str("\x00")),
				Sym("_impl_item"),
			)),
			Optional(Choice(Pat(`\n`), Str(";"), Str("\x00"))),
		))
		g.Define("_impl_body", Seq(
			Str("{"),
			Optional(Alias(Sym("_impl_statement_list"), "statement_list", true)),
			Str("}"),
		))
		g.Define("impl_block", Seq(
			Optional(Field("cache", Sym("fn_cache_modifier"))),
			Optional(Field("locked", Str("locked"))),
			Str("impl"),
			Field("type", Choice(Sym("generic_type"), Sym("identifier"))),
			Field("body", Alias(Sym("_impl_body"), "block", true)),
		))

		// --- unless statement ---
		// unless cond { body }
		g.Define("unless_statement", Seq(
			Str("unless"),
			Field("condition", Sym("_expression")),
			Sym("block"),
		))

		// --- until statement ---
		// until cond { body }
		g.Define("until_statement", Seq(
			Str("until"),
			Field("condition", Sym("_expression")),
			Sym("block"),
		))

		// --- repeat statement ---
		// repeat 5 { body }
		g.Define("repeat_statement", Seq(
			Str("repeat"),
			Field("count", Sym("_expression")),
			Sym("block"),
		))

		// --- list comprehension ---
		// [x * 2 for x in items if x > 0]
		// [f"{i}:{v}" for i, v in items if i > 0]
		g.Define("list_comprehension", Seq(
			Str("["),
			Field("expr", Sym("_expression")),
			Str("for"),
			Choice(
				Seq(Field("index", Sym("identifier")), Str(","), Field("var", Sym("identifier"))),
				Field("var", Sym("identifier")),
			),
			Str("in"),
			Field("iterable", Sym("_expression")),
			Optional(Seq(Str("if"), Field("filter", Sym("_expression")))),
			Str("]"),
		))

		// --- parallel comprehension ---
		// parallel(8) [fetch(u)? for u in urls if u != ""]
		// parallel [work(i) for i in 0..10]
		g.Define("parallel_comprehension", Seq(
			Str("parallel"),
			Optional(Seq(Str("("), Field("workers", Sym("_expression")), Str(")"))),
			Str("["),
			Field("expr", Sym("_expression")),
			Str("for"),
			Choice(
				Seq(Field("index", Sym("identifier")), Str(","), Field("var", Sym("identifier"))),
				Field("var", Sym("identifier")),
			),
			Str("in"),
			Field("iterable", Sym("_expression")),
			Optional(Seq(Str("if"), Field("filter", Sym("_expression")))),
			Str("]"),
		))

		// --- collection literals ---
		// [1, 2, 3], []
		g.Define("list_literal", PrecDynamic(-2, Seq(
			Str("["),
			Optional(Seq(
				CommaSep1(Sym("_expression")),
				Optional(Str(",")),
			)),
			Str("]"),
		)))

		// map{"a": 1, "b": 2}, map{}
		g.Define("map_literal_entry", Seq(
			Field("key", Sym("_expression")),
			Str(":"),
			Field("value", Sym("_expression")),
		))

		g.Define("map_literal", Seq(
			Str("map"),
			Str("{"),
			Optional(Seq(
				CommaSep1(Sym("map_literal_entry")),
				Optional(Str(",")),
			)),
			Str("}"),
		))

		// map{k: v for x in items if cond}
		// Shares map_literal_entry prefix with map_literal so LR(1) decides on `,`/`}` vs `for`.
		g.Define("map_comprehension", Seq(
			Str("map"),
			Str("{"),
			Field("entry", Sym("map_literal_entry")),
			Str("for"),
			Choice(
				Seq(Field("index", Sym("identifier")), Str(","), Field("var", Sym("identifier"))),
				Field("var", Sym("identifier")),
			),
			Str("in"),
			Field("iterable", Sym("_expression")),
			Optional(Seq(Str("if"), Field("filter", Sym("_expression")))),
			Str("}"),
		))

		// --- declarative CLI flags block ---
		// flags! {
		//     dry_run: bool = false, short: "n", "preview without executing"
		//     port: int = 8080, "listen port"
		// }
		g.Define("flag_short_opt", Seq(
			Field("option", Sym("identifier")),
			Str(":"),
			Field("value", Sym("_string_literal")),
		))

		g.Define("flag_field", Seq(
			Field("name", Sym("identifier")),
			Str(":"),
			Field("type", Sym("_simple_type")),
			Optional(Seq(Str("="), Field("default", Sym("_expression")))),
			Optional(Seq(
				Str(","),
				Choice(
					Seq(Field("short", Sym("flag_short_opt")), Optional(Seq(Str(","), Field("usage", Sym("_string_literal"))))),
					Field("usage", Sym("_string_literal")),
				),
			)),
		))

		g.Define("flags_block", Seq(
			Str("flags!"),
			Str("{"),
			Repeat(Seq(Sym("flag_field"), Optional(Str(";")))),
			Str("}"),
		))

		// --- swap statement ---
		// swap(a, b)
		g.Define("swap_statement", Seq(
			Str("swap"),
			Str("("),
			Field("a", Sym("_expression")),
			Str(","),
			Field("b", Sym("_expression")),
			Str(")"),
		))

		// =============================================
		// LOW-LEVEL MEMORY MANAGEMENT FEATURES
		// =============================================

		// --- arena block: bump allocator ---
		// arena scratch { body } or arena scratch 1024*1024 { body }
		g.Define("arena_block", Seq(
			Str("arena"),
			Field("name", Sym("identifier")),
			Optional(Field("size", Sym("_expression"))),
			Sym("block"),
		))

		// --- pin/unpin: GC pinning ---
		// pin data / unpin data
		g.Define("pin_statement", Seq(
			Str("pin"),
			Field("name", Sym("identifier")),
		))
		g.Define("unpin_statement", Seq(
			Str("unpin"),
			Field("name", Sym("identifier")),
		))

		// --- unsafe cast: zero-copy type conversion ---
		// unsafe cast(expr, TargetType)
		g.Define("unsafe_cast", Seq(
			Str("unsafe"),
			Str("cast"),
			Str("("),
			Field("expr", Sym("_expression")),
			Str(","),
			Field("target_type", Sym("_type")),
			Str(")"),
		))

		// --- mmap block: memory-mapped file ---
		// mmap file "data.bin" as data []byte { body }
		g.Define("mmap_block", Seq(
			Str("mmap"),
			Str("file"),
			Field("path", Sym("_string_literal")),
			Optional(Field("writable", Str("writable"))),
			Str("as"),
			Field("name", Sym("identifier")),
			Field("type", Sym("_type")),
			Sym("block"),
		))

		// --- packed annotation ---
		// packed struct Packet { ... }
		g.Define("packed_annotation", Seq(
			Str("packed"),
			Field("decl", Sym("_statement")),
		))

		// --- vectorize hint ---
		// vectorize for v in items { body }
		g.Define("vectorize_statement", Seq(
			Str("vectorize"),
			Str("for"),
			Field("var", Sym("identifier")),
			Str("in"),
			Field("range", Sym("_expression")),
			Sym("block"),
		))

		// =============================================
		// CONCURRENCY FEATURES
		// =============================================

		// --- select! with sugar ---
		g.Define("select_arm", Choice(
			Seq(Field("var", Sym("identifier")), Str("from"), Field("chan", Sym("_expression")), Str("=>"), Field("body", Sym("_expression"))),
			Seq(Str("timeout"), Field("duration", Sym("_expression")), Str("=>"), Field("body", Sym("_expression"))),
			Seq(Str("default"), Str("=>"), Field("body", Sym("_expression"))),
		))
		g.Define("select_block", Seq(
			Str("select!"),
			Str("{"),
			Repeat1(Seq(Sym("select_arm"), Optional(Str(",")))),
			Str("}"),
		))

		// --- fan out: goroutine pool ---
		// fan out workers, 10 { body }
		g.Define("fan_out_block", Seq(
			Str("fan"),
			Str("out"),
			Field("name", Sym("identifier")),
			Str(","),
			Field("count", Sym("_expression")),
			Sym("block"),
		))

		// --- fan in: merge channels ---
		// fan in [ch1, ch2, ch3]
		g.Define("fan_in_expression", Seq(
			Str("fan"),
			Str("in"),
			Str("["),
			CommaSep1(Field("channels", Sym("_expression"))),
			Str("]"),
		))

		// --- pipeline: chained channel processing ---
		// data |> filter(valid) |> transform(normalize)
		g.Define("_pipe_op", Token(Seq(Str("|"), Str(">"))))
		g.Define("pipeline_expression", PrecLeft(1, Seq(
			Field("left", Sym("_expression")),
			Alias(Sym("_pipe_op"), "|>", false),
			Field("right", Sym("_expression")),
		)))

		// --- concurrent: structured concurrency ---
		// concurrent { stmt1; stmt2 }
		g.Define("concurrent_block", Seq(
			Str("concurrent"),
			Sym("block"),
		))

		// --- concurrent expression: parallel typed tuple fan-out ---
		// let (a, b) = concurrent(fetchA()?, fetchB()?)?
		g.Define("concurrent_expression", Seq(
			Str("concurrent"),
			Str("("),
			CommaSep1(Sym("_expression")),
			Optional(Str(",")),
			Str(")"),
		))

		// --- throttle: rate limiter ---
		// throttle 100 { body }
		// throttle 100 { } — defaults: burst=1
		// throttle 100 burst 10 { } — explicit burst
		g.Define("throttle_block", Seq(
			Str("throttle"),
			Field("rate", Sym("_expression")),
			Optional(Seq(Str("burst"), Field("burst", Sym("_expression")))),
			Sym("block"),
		))

		// --- retry: with backoff ---
		// retry 3 { body }
		// retry 3 { } — defaults: delay=100ms, backoff=exponential
		// retry 5 delay 500 backoff 2 { } — 500ms initial, 2x multiplier
		// retry 5 delay 500 context ctx { } — cancel attempts and backoff with ctx
		g.Define("retry_block", Seq(
			Str("retry"),
			Field("count", Sym("_expression")),
			Optional(Seq(Str("delay"), Field("delay", Sym("_expression")))),
			Optional(Seq(Str("backoff"), Field("backoff", Sym("_expression")))),
			Optional(Seq(Str("context"), Field("context", Sym("_expression")))),
			Sym("block"),
		))

		// --- breaker: circuit breaker ---
		// breaker "service" { body }
		// breaker "name" { } — defaults: threshold=5, cooldown=30s
		// breaker "name" threshold 10 cooldown 60 { } — explicit config
		g.Define("breaker_block", Seq(
			Str("breaker"),
			Field("name", Sym("_string_literal")),
			Optional(Seq(Str("threshold"), Field("threshold", Sym("_expression")))),
			Optional(Seq(Str("cooldown"), Field("cooldown", Sym("_expression")))),
			Sym("block"),
		))

		// --- logging: level statements ---
		// info "message"
		// info "message", key: value, key2: value2
		// info "message", bare_ident, key: value
		//
		// NOTE: message uses _string_literal (not _expression) to avoid grammar
		// ambiguity where the comma after the message could be parsed as Go's comma
		// operator within an expression.
		g.Define("log_attr", Choice(
			Seq(Field("key", Sym("identifier")), Str(":"), Field("value", Sym("_expression"))),
			Field("bare", Sym("identifier")),
		))

		// Log level uses identifier so that "info", "debug", etc. are NOT
		// keyword-extracted.  This keeps them usable as normal Go identifiers
		// (e.g. info := getInfo()). The transpiler validates the level text.
		g.Define("log_statement", Seq(
			Field("level", Sym("identifier")),
			Field("message", Choice(Sym("_string_literal"), Sym("fstring"))),
			Optional(Repeat1(Seq(Str(","), Sym("log_attr")))),
		))

		// --- logging: with block (scoped context) ---
		// with key: value, key2: value2 { body }
		// with bare_ident, key: value { body }
		// NOTE: uses identifier (not Str("with")) to prevent keyword extraction.
		// The transpiler validates the identifier text is "with".
		g.Define("log_with_block", Seq(
			Sym("identifier"),
			Sym("log_attr"),
			Optional(Repeat1(Seq(Str(","), Sym("log_attr")))),
			Sym("block"),
		))

		// --- logging: time block (named timing) ---
		// time "name" { body }
		// time "name", key: value { body }
		// NOTE: uses identifier (not Str("time")) to prevent keyword extraction.
		// The transpiler validates the identifier text is "time".
		// Name uses _string_literal to avoid ambiguity (same rationale as log_statement message).
		g.Define("log_time_block", PrecDynamic(1, Seq(
			Sym("identifier"),
			Field("name", Choice(Sym("_string_literal"), Sym("fstring"))),
			Optional(Repeat1(Seq(Str(","), Sym("log_attr")))),
			Sym("block"),
		)))

		// --- logging: log.config! top-level directive ---
		// log.config!(level: .info, time: .relative, format: .pretty)
		// NOTE: log_config_enum_value is a named rule (not inline Seq) so Field() captures it correctly
		g.Define("log_config_enum_value", Seq(
			Str("."),
			Field("name", Sym("identifier")),
		))

		g.Define("log_config_option", Seq(
			Field("key", Sym("identifier")),
			Str(":"),
			Field("value", Sym("log_config_enum_value")),
		))

		g.Define("log_config_callee", Token(Prec(11, Seq(
			Str("log"), Str("."), Str("config"), Str("!"),
		))))

		g.Define("log_config", Seq(
			Field("callee", Sym("log_config_callee")),
			Str("("),
			Sym("log_config_option"),
			Optional(Repeat1(Seq(Str(","), Sym("log_config_option")))),
			Str(")"),
		))

		// --- logging: color.* expression helpers ---
		// color.red(expr), color.bold(expr), color.cyan(expr), etc.
		// Combined into a single token so color/red/bold/etc. are not reserved keywords.
		g.Define("color_callee", Token(Prec(11, Seq(
			Str("color"), Str("."),
			Choice(
				Str("red"), Str("green"), Str("yellow"), Str("blue"),
				Str("magenta"), Str("cyan"), Str("gray"),
				Str("bold"), Str("dim"), Str("italic"), Str("underline"),
			),
		))))

		g.Define("color_call", Seq(
			Field("callee", Sym("color_callee")),
			Str("("),
			Field("value", Sym("_expression")),
			Str(")"),
		))

		// --- contextual `match` and `unsafe` identifier support ---
		// Allows `match` to remain usable as a variable/parameter/field/selector name
		// (e.g. `match := re.FindString(s)`, `let match = ...`, `fn f(match: string)`, `r.match`)
		// while keeping `match expr { ... }` parsed as match_expression, and allows
		// Go's stdlib `unsafe` package (e.g. `unsafe.Pointer(p)`) alongside `unsafe cast(expr, T)`.
		matchIdent := Alias(Str("match"), "identifier", true)
		unsafeIdent := Alias(Str("unsafe"), "identifier", true)
		identOrMatch := Choice(Sym("identifier"), matchIdent)
		AppendChoice(g, "_expression", matchIdent)
		AppendChoice(g, "_expression", unsafeIdent)
		for _, ruleName := range []string{
			"let_declaration",
			"let_typed_binding",
			"let_struct_field",
			"let_slice_declaration",
			"fn_typed_param",
			"var_spec",
			"const_spec",
			"field_declaration",
			"parameter_declaration",
			"for_in_statement",
			"for_in_index_statement",
			"struct_field_decl",
			"safe_navigation",
			"named_argument",
			"if_let_statement",
			"guard_let_statement",
		} {
			if r, ok := g.Rules[ruleName]; ok {
				g.Define(ruleName, replaceIdentSym(r, identOrMatch))
			}
		}
		// Allow `obj.match` selector fields (note `_field_identifier` is inlined by go_grammar.go).
		if r, ok := g.Rules["_field_identifier"]; ok {
			g.Define("_field_identifier", Choice(r, matchIdent))
		}

		// Wire into grammar
		for _, r := range []*Rule{
			Sym("struct_declaration"),
			Sym("enum_declaration"),
			Sym("derive_declaration"),
			Sym("impl_block"),
			Sym("log_config"),
			Sym("fn_declaration"),
			Sym("theorem_declaration"),
			Sym("schema_block"),
			Sym("component_declaration"),
		} {
			AppendChoice(g, "_top_level_declaration", r)
		}

		for _, r := range []*Rule{
			Sym("match_expression"),
			Sym("null_coalesce"),
			Sym("safe_navigation"),
			Sym("error_propagation"),
			Sym("postfix_try"),
			Sym("error_or_expression"),
			Sym("lambda_expression"),
			Sym("ternary_expression"),
			Sym("range_expression"),
			Sym("in_expression"),
			Sym("fstring"),
			Sym("shell_command"),
			Sym("duration_literal"),
			Sym("size_literal"),
			Sym("regex_literal"),
			Sym("sql_query"),
			Sym("gsx_template"),
			Sym("selena_shader"),
			Sym("elio_kernel"),
			Sym("list_comprehension"),
			Sym("parallel_comprehension"),
			Sym("list_literal"),
			Sym("map_literal"),
			Sym("map_comprehension"),
			// Low-level
			Sym("unsafe_cast"),
			// Concurrency
			Sym("fan_in_expression"),
			Sym("concurrent_expression"),
			Sym("pipeline_expression"),
			// if-as-expression: allows if_statement in expression position
			Sym("if_statement"),
			// Logging
			Sym("color_call"),
		} {
			AppendChoice(g, "_expression", r)
		}

		for _, r := range []*Rule{
			Sym("let_declaration"),
			Sym("let_multi_declaration"),
			Sym("let_struct_declaration"),
			Sym("let_slice_declaration"),
			Sym("struct_declaration"),
			Sym("enum_declaration"),
			Sym("match_expression"),
			Sym("if_let_statement"),
			Sym("for_in_statement"),
			Sym("for_in_index_statement"),
			Sym("guard_statement"),
			Sym("guard_let_statement"),
			Sym("defer_error"),
			Sym("unless_statement"),
			Sym("until_statement"),
			Sym("repeat_statement"),
			Sym("swap_statement"),
			Sym("derive_declaration"),
			Sym("impl_block"),
			// Low-level
			Sym("arena_block"),
			Sym("pin_statement"),
			Sym("unpin_statement"),
			Sym("mmap_block"),
			Sym("packed_annotation"),
			Sym("vectorize_statement"),
			// Concurrency
			Sym("select_block"),
			Sym("fan_out_block"),
			Sym("concurrent_block"),
			Sym("throttle_block"),
			Sym("retry_block"),
			Sym("breaker_block"),
			// Logging
			Sym("log_statement"),
			Sym("log_with_block"),
			Sym("log_time_block"),
			// CLI flags & schemas
			Sym("flags_block"),
			Sym("schema_block"),
			Sym("theorem_declaration"),
			Sym("invariant_statement"),
		} {
			AppendChoice(g, "_statement", r)
		}

		// GLR conflicts for keyword ambiguities
		AddConflict(g, "_statement", "let_declaration")
		AddConflict(g, "_statement", "let_multi_declaration")
		AddConflict(g, "_statement", "let_struct_declaration")
		AddConflict(g, "_statement", "let_slice_declaration")
		AddConflict(g, "_statement", "enum_declaration")
		AddConflict(g, "_statement", "match_expression")
		AddConflict(g, "_expression", "error_propagation")
		AddConflict(g, "_expression", "safe_navigation")
		AddConflict(g, "_expression", "null_coalesce")
		AddConflict(g, "_expression", "lambda_expression")
		AddConflict(g, "_expression", "match_expression")
		AddConflict(g, "_expression", "ternary_expression")
		AddConflict(g, "_expression", "list_literal")
		AddConflict(g, "_simple_type", "list_literal")

		// ternary ? vs safe_navigation ?. vs null_coalesce ??
		AddConflict(g, "ternary_expression", "safe_navigation")
		AddConflict(g, "ternary_expression", "null_coalesce")
		AddConflict(g, "ternary_expression", "error_propagation")

		// error_propagation ? vs safe_navigation ?. vs null_coalesce ??
		AddConflict(g, "error_propagation", "safe_navigation")
		AddConflict(g, "error_propagation", "null_coalesce")
		AddConflict(g, "safe_navigation", "null_coalesce")

		// postfix_try conflicts: expr? vs ternary expr?expr:expr vs null_coalesce ?? vs safe_nav ?.
		AddConflict(g, "_expression", "postfix_try")
		AddConflict(g, "postfix_try", "ternary_expression")
		AddConflict(g, "postfix_try", "null_coalesce")
		AddConflict(g, "postfix_try", "safe_navigation")
		AddConflict(g, "postfix_try", "error_propagation")

		// match_arm body can be expression or block, conflicts with Go block parsing
		AddConflict(g, "match_arm", "_expression")

		// lambda body vs binary expression: _lambda_body with PrecRight(-100)
		// ensures fn(x) x * 2 parses as fn(x) (x * 2)
		AddConflict(g, "lambda_expression", "binary_expression")

		// let_multi/struct/slice conflict with let_declaration on the "let" keyword
		AddConflict(g, "let_declaration", "let_multi_declaration")
		AddConflict(g, "let_declaration", "let_struct_declaration")
		AddConflict(g, "let_declaration", "let_slice_declaration")

		// typed annotations: identifier can start both typed and untyped alternatives
		AddConflict(g, "lambda_typed_param", "identifier")
		AddConflict(g, "let_typed_binding", "identifier")

		// New feature conflicts
		AddConflict(g, "_statement", "if_let_statement")
		AddConflict(g, "_statement", "for_in_statement")
		AddConflict(g, "_statement", "for_in_index_statement")
		AddConflict(g, "_statement", "guard_statement")
		AddConflict(g, "_statement", "guard_let_statement")
		AddConflict(g, "guard_statement", "guard_let_statement")
		AddConflict(g, "_statement", "defer_error")
		AddConflict(g, "_statement", "unless_statement")
		AddConflict(g, "_statement", "until_statement")
		AddConflict(g, "_statement", "repeat_statement")
		AddConflict(g, "_statement", "swap_statement")
		AddConflict(g, "_statement", "derive_declaration")
		AddConflict(g, "_statement", "impl_block")
		AddConflict(g, "_statement", "schema_block")
		AddConflict(g, "_statement", "theorem_declaration")
		AddConflict(g, "_expression", "list_comprehension")
		AddConflict(g, "_expression", "parallel_comprehension")
		AddConflict(g, "parallel_comprehension", "_expression")
		AddConflict(g, "parallel_comprehension", "for_in_statement")
		AddConflict(g, "_expression", "concurrent_expression")

		// for_in conflicts with for_in_index on "for" keyword
		AddConflict(g, "for_in_statement", "for_in_index_statement")

		// if_let starts with "if" like Go's if_statement
		AddConflict(g, "if_let_statement", "if_statement")

		// if_statement can be both _statement and _expression (if-as-expression)
		AddConflict(g, "_expression", "if_statement")

		// list_comprehension has "for" and "if" inside expressions
		AddConflict(g, "list_comprehension", "_expression")
		AddConflict(g, "list_comprehension", "for_in_statement")

		// impl_block has block like function_declaration
		AddConflict(g, "_top_level_declaration", "impl_block")
		AddConflict(g, "_top_level_declaration", "derive_declaration")
		AddConflict(g, "_statement", "struct_declaration")

		// --- Low-level feature conflicts ---
		AddConflict(g, "_statement", "arena_block")
		AddConflict(g, "_statement", "pin_statement")
		AddConflict(g, "_statement", "unpin_statement")
		AddConflict(g, "_statement", "mmap_block")
		AddConflict(g, "_statement", "packed_annotation")
		AddConflict(g, "_statement", "vectorize_statement")
		AddConflict(g, "_expression", "unsafe_cast")

		// unsafe_cast starts with "unsafe" which is a Go keyword (unsafe block)
		AddConflict(g, "unsafe_cast", "_expression")

		// packed_annotation wraps a _statement
		AddConflict(g, "packed_annotation", "_statement")

		// vectorize starts with "vectorize for" — "for" conflicts with for_in
		AddConflict(g, "vectorize_statement", "for_in_statement")

		// --- Concurrency feature conflicts ---
		AddConflict(g, "_statement", "select_block")
		AddConflict(g, "_statement", "fan_out_block")
		AddConflict(g, "_statement", "concurrent_block")
		AddConflict(g, "_statement", "throttle_block")
		AddConflict(g, "_statement", "retry_block")
		AddConflict(g, "_statement", "breaker_block")
		AddConflict(g, "_expression", "fan_in_expression")

		// --- Logging feature conflicts ---
		AddConflict(g, "_statement", "log_statement")
		AddConflict(g, "log_statement", "log_attr")
		AddConflict(g, "log_statement", "log_time_block")
		AddConflict(g, "log_attr", "log_time_block")
		AddConflict(g, "_statement", "log_with_block")
		AddConflict(g, "_statement", "log_time_block")
		AddConflict(g, "_expression", "color_call")
		AddConflict(g, "_top_level_declaration", "log_config")

		// fan in/out both start with "fan"
		AddConflict(g, "fan_in_expression", "fan_out_block")

		// select_arm body is an expression — conflicts with other expression rules
		AddConflict(g, "select_arm", "_expression")

		// --- extras: narrow whitespace to what real Go accepts ---
		//
		// The base Go grammar's extras use `\s`, which this engine's regex
		// dialect expands to `[\t\n\r \f\v]` (form feed and vertical tab
		// included, not just the real Go whitespace set). Since ferrous-
		// wheel's transpiler frequently echoes source spans verbatim into
		// the generated Go (e.g. package_clause has no dedicated emitter —
		// see validateTopLevelDeclarationsOnly), any character we treat as
		// insignificant "extra" filler can end up copied byte-for-byte into
		// output that real Go's scanner then rejects: `package<VT>foo`
		// parses fine here (VT skipped as an extra) but is `ILLEGAL` to
		// go/parser, since Go only treats space/tab/CR/NL as whitespace
		// (form feed and vertical tab are ordinary — invalid — characters
		// in Go source outside of string/rune literals and comments).
		// Restricting extras to Go's actual whitespace set closes that gap.
		g.SetExtras(
			Sym("comment"),
			Pat(`[ \t\r\n]`),
		)

		// Prune unused Go grammar helper rule so grammar validation reports zero warnings.
		deleteRule(g, "field_name_list")

		g.EnableLRSplitting = true
	})
}

func deleteRule(g *GrammarType, name string) {
	delete(g.Rules, name)
	for i, n := range g.RuleOrder {
		if n == name {
			g.RuleOrder = append(g.RuleOrder[:i], g.RuleOrder[i+1:]...)
			return
		}
	}
}

// restrictBareTrailingDotFloat rewrites the decimal branch of Go's
// float_literal rule so that "digits '.'" with neither fraction digits nor
// an exponent is no longer an accepting token. See the comment above its
// call site in Grammar() for why: it's what lets `0..10` lex as
// int_literal + range_op + int_literal instead of float_literal + "." +
// int_literal.
//
// It expects the exact shape produced by go_grammar.go's float_literal
// definition:
//
//	Token(Choice(
//	    Choice(altA, altB, altC),  // decimal forms
//	    hexFloat,                  // hex float form
//	))
//	altA = Seq(intDigits, Str("."), Choice(fractionDigits, Blank()), Choice(exponent, Blank()))
//
// If the shape doesn't match (e.g. the base grammar changes upstream), it
// returns ok=false and the caller leaves the original rule untouched
// rather than risk emitting a malformed grammar.
func restrictBareTrailingDotFloat(floatRule *Rule) (*Rule, bool) {
	if floatRule == nil || floatRule.Kind != RuleToken || len(floatRule.Children) != 1 {
		return nil, false
	}
	outer := floatRule.Children[0]
	if outer.Kind != RuleChoice || len(outer.Children) != 2 {
		return nil, false
	}
	decimalChoice := outer.Children[0]
	hexFloat := outer.Children[1]
	if decimalChoice.Kind != RuleChoice || len(decimalChoice.Children) != 3 {
		return nil, false
	}
	altA, altB, altC := decimalChoice.Children[0], decimalChoice.Children[1], decimalChoice.Children[2]
	if altA.Kind != RuleSeq || len(altA.Children) != 4 {
		return nil, false
	}
	intPart, dotLit := altA.Children[0], altA.Children[1]
	fractionChoice, exponentChoice := altA.Children[2], altA.Children[3]
	if fractionChoice.Kind != RuleChoice || len(fractionChoice.Children) != 2 {
		return nil, false
	}
	if exponentChoice.Kind != RuleChoice || len(exponentChoice.Children) != 2 {
		return nil, false
	}
	fractionDigits := fractionChoice.Children[0]
	exponentSeq := exponentChoice.Children[0]

	// Was: Choice(fractionDigits, Blank()) followed by Choice(exponentSeq, Blank())
	// — independently optional, so both can be blank at once (the bare
	// "digits." case). Now: either fraction digits are present (exponent
	// stays optional), or fraction digits are absent and the exponent is
	// required.
	newAltA := Seq(
		intPart,
		dotLit,
		Choice(
			Seq(fractionDigits, exponentChoice),
			Seq(Blank(), exponentSeq),
		),
	)

	return Token(Choice(Choice(newAltA, altB, altC), hexFloat)), true
}

func scaleExprPrecedence(r *Rule) *Rule {
	if r == nil {
		return nil
	}
	if r.Kind == RuleToken || r.Kind == RuleImmToken {
		return r
	}
	clone := *r
	if (r.Kind == RulePrec || r.Kind == RulePrecLeft || r.Kind == RulePrecRight) && r.Prec > 0 {
		clone.Prec = (r.Prec + 1) * 2
	}
	if len(r.Children) > 0 {
		clone.Children = make([]*Rule, len(r.Children))
		for i, c := range r.Children {
			clone.Children[i] = scaleExprPrecedence(c)
		}
	}
	return &clone
}

func replaceIdentSym(r *Rule, replacement *Rule) *Rule {
	if r == nil {
		return nil
	}
	if r.Kind == RuleSymbol && r.Value == "identifier" {
		return replacement
	}
	if r.Kind == RuleToken || r.Kind == RuleImmToken {
		return r
	}
	clone := *r
	if len(r.Children) > 0 {
		clone.Children = make([]*Rule, len(r.Children))
		for i, c := range r.Children {
			clone.Children[i] = replaceIdentSym(c, replacement)
		}
	}
	return &clone
}
