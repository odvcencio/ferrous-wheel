;; Extension: ferrous_wheel (extends go)
;; Ferrous Wheel highlight queries — parent-scoped and strictly validated.

;; ─── Script header ───────────────────────────────────────────────────────────
(shebang) @comment

;; ─── Builtin self ────────────────────────────────────────────────────────────
((identifier) @variable.builtin
  (#eq? @variable.builtin "self"))

;; ─── Functions & calls ───────────────────────────────────────────────────────
(fn_declaration "locked" @keyword)
(fn_cache_modifier "memo" @keyword)
(fn_cache_modifier "cached" @keyword)
(fn_cache_opt key: (identifier) @property)
(fn_cache_opt flag: (identifier) @constant)
(fn_declaration "fn" @keyword)
(fn_declaration name: (identifier) @function)
(fn_declaration "->" @operator)
(fn_declaration "=>" @operator)
(fn_typed_param name: (identifier) @variable.parameter)
(fn_typed_param "..." @operator)
(fn_mut_self_param "mut" @keyword)
(fn_mut_self_param name: (identifier) @variable.builtin)

(named_argument name: (identifier) @variable.parameter)

;; ─── Type system ─────────────────────────────────────────────────────────────
(struct_declaration "struct" @keyword)
(struct_declaration name: (identifier) @type.definition)
(struct_field_decl name: (identifier) @property)
(struct_field_decl "where" @keyword)
(struct_invariant "invariant" @keyword)

(requires_clause "requires" @keyword)
(ensures_clause "ensures" @keyword)
(decreases_clause "decreases" @keyword)
(loop_invariant_clause "invariant" @keyword)
(invariant_statement "invariant" @keyword)

(theorem_declaration "theorem" @keyword)
(theorem_declaration name: (identifier) @function)
(theorem_declaration "proves" @keyword)
(theorem_declaration "by" @keyword)
(theorem_declaration tactic: (identifier) @constant)

(schema_block "schema!" @keyword)
(schema_table kind: (identifier) @keyword)
(schema_table name: (identifier) @type.definition)
(schema_column name: (identifier) @property)
(schema_col_opt key: (identifier) @property)
(schema_col_opt flag: (identifier) @constant)

(component_declaration ["component" "island"] @keyword)
(component_declaration name: (identifier) @type.definition)
(component_declaration "=>" @operator)

(enum_declaration "enum" @keyword)
(enum_declaration name: (identifier) @type.definition)
(enum_variant name: (identifier) @constructor)

(derive_declaration "derive" @keyword)
(derive_declaration trait: (identifier) @type)
(derive_declaration "for" @keyword)
(derive_declaration type: (identifier) @type)

(impl_block "locked" @keyword)
(impl_block "impl" @keyword)
(impl_block type: (identifier) @type)

;; ─── Bindings & lambdas ──────────────────────────────────────────────────────
(let_declaration "let" @keyword)
(let_declaration "mut" @keyword)
(let_declaration name: (identifier) @variable.definition)

(let_multi_declaration "let" @keyword)
(let_multi_declaration "mut" @keyword)
(let_multi_declaration (identifier) @variable.definition)
(let_typed_binding name: (identifier) @variable.definition)

(let_struct_declaration "let" @keyword)
(let_struct_declaration "mut" @keyword)
(let_struct_field field: (identifier) @property)
(let_struct_field alias: (identifier) @variable.definition)

(let_slice_declaration "let" @keyword)
(let_slice_declaration "mut" @keyword)
(let_slice_declaration (identifier) @variable.definition)
(let_slice_rest "..." @operator)
(let_slice_rest name: (identifier) @variable.definition)

(lambda_expression "fn" @keyword)
(lambda_expression "->" @operator)
(lambda_expression "=>" @operator)
(lambda_expression (lambda_params (identifier) @variable.parameter))
(lambda_typed_param name: (identifier) @variable.parameter)

;; ─── Literals ────────────────────────────────────────────────────────────────
(map_literal "map" @keyword)
(map_literal_entry key: (identifier) @property)
(map_comprehension "map" @keyword)
(map_comprehension "for" @keyword)
(map_comprehension "in" @keyword)
(map_comprehension "if" @keyword)
(map_comprehension index: (identifier) @variable.definition)
(map_comprehension var: (identifier) @variable.definition)

;; ─── Pattern matching ────────────────────────────────────────────────────────
(match_expression "match" @keyword)
(match_expression subject: (identifier) @variable)
(match_arm pattern: (identifier) @constant)
(match_arm "=>" @operator)
(match_arm "if" @keyword)

(if_let_statement "if" @keyword)
(if_let_statement "let" @keyword)
(if_let_statement pattern: (identifier) @variable.definition)
(if_let_variant variant: (identifier) @constructor)
(if_let_variant binding: (identifier) @variable.definition)

;; ─── Expressions & error handling ────────────────────────────────────────────
(error_propagation "try" @keyword)
(postfix_try "?" @operator)
(error_or_expression "or" @keyword)
(error_or_handler err: (identifier) @variable.definition)
(error_or_handler "=>" @operator)

(safe_navigation "?." @operator)
(safe_navigation field: (identifier) @property)

(null_coalesce "??" @operator)

(ternary_expression "?" @operator)
(ternary_expression ":" @operator)

(fstring) @string.special
(shell_command) @string.special
(regex_literal) @string.special
(sql_query) @string.special
(gsx_template) @string.special
(selena_shader) @string.special
(elio_kernel) @string.special
(duration_literal) @number
(size_literal) @number

(range_expression [".." "..="] @operator)

(in_expression ["in" "!in"] @keyword)

(list_comprehension "for" @keyword)
(list_comprehension "in" @keyword)
(list_comprehension "if" @keyword)
(list_comprehension index: (identifier) @variable.definition)
(list_comprehension var: (identifier) @variable.definition)

(parallel_comprehension "parallel" @keyword)
(parallel_comprehension "for" @keyword)
(parallel_comprehension "in" @keyword)
(parallel_comprehension "if" @keyword)
(parallel_comprehension index: (identifier) @variable.definition)
(parallel_comprehension var: (identifier) @variable.definition)

(pipeline_expression "|>" @operator)
(pipeline_expression right: (identifier) @function)

;; ─── Control flow ────────────────────────────────────────────────────────────
(for_in_statement "for" @keyword)
(for_in_statement "in" @keyword)
(for_in_statement var: (identifier) @variable.definition)

(for_in_index_statement "for" @keyword)
(for_in_index_statement "in" @keyword)
(for_in_index_statement index: (identifier) @variable.definition)
(for_in_index_statement var: (identifier) @variable.definition)

(guard_statement "guard" @keyword)
(guard_statement "else" @keyword)

(guard_let_statement "guard" @keyword)
(guard_let_statement "let" @keyword)
(guard_let_statement "mut" @keyword)
(guard_let_statement pattern: (identifier) @variable.definition)
(guard_let_statement "where" @keyword)
(guard_let_statement "else" @keyword)

(unless_statement "unless" @keyword)
(until_statement "until" @keyword)

(repeat_statement "repeat" @keyword)

(swap_statement "swap" @keyword)
(defer_bang) @keyword

;; ─── Logging ─────────────────────────────────────────────────────────────────
(log_statement level: (identifier) @function.builtin)
(log_attr key: (identifier) @property)
(log_with_block . (identifier) @keyword)
(log_time_block . (identifier) @keyword)
(log_config "log" @variable.builtin)
(log_config "config" @function.builtin)
(log_config "!" @operator)
(log_config_option key: (identifier) @property)
(log_config_enum_value name: (identifier) @constant)
(color_call (color_callee) @function.builtin)

;; ─── CLI flags ───────────────────────────────────────────────────────────────
(flags_block "flags!" @keyword)
(flag_field name: (identifier) @variable.definition)
(flag_short_opt option: (identifier) @property)

;; ─── Low-level memory ────────────────────────────────────────────────────────
(arena_block "arena" @keyword)
(arena_block name: (identifier) @variable.definition)

(pin_statement "pin" @keyword)
(pin_statement name: (identifier) @variable)

(unpin_statement "unpin" @keyword)
(unpin_statement name: (identifier) @variable)

(unsafe_cast "unsafe" @keyword)
(unsafe_cast "cast" @function.builtin)

(mmap_block "mmap" @keyword)
(mmap_block "file" @keyword)
(mmap_block "as" @keyword)
(mmap_block name: (identifier) @variable.definition)

(packed_annotation "packed" @attribute)
(vectorize_statement "vectorize" @attribute)
(vectorize_statement "for" @keyword)
(vectorize_statement "in" @keyword)
(vectorize_statement var: (identifier) @variable.definition)

;; ─── Concurrency ─────────────────────────────────────────────────────────────
(select_block "select!" @keyword)
(select_arm var: (identifier) @variable.definition)
(select_arm "from" @keyword)
(select_arm chan: (identifier) @variable)
(select_arm "=>" @operator)
(select_arm "timeout" @keyword)
(select_arm "default" @keyword)

(fan_out_block "fan" @keyword)
(fan_out_block "out" @keyword)
(fan_out_block name: (identifier) @variable.definition)

(fan_in_expression "fan" @keyword)
(fan_in_expression "in" @keyword)

(concurrent_block "concurrent" @keyword)
(concurrent_expression "concurrent" @keyword)

(throttle_block "throttle" @keyword)
(throttle_block "burst" @keyword)

(retry_block "retry" @keyword)
(retry_block "delay" @keyword)
(retry_block "backoff" @keyword)
(retry_block "context" @keyword)

(breaker_block "breaker" @keyword)
(breaker_block "threshold" @keyword)
(breaker_block "cooldown" @keyword)
