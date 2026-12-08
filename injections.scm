;; Embedded DSL language injections for Ferrous Wheel.

(sql_query) @injection.content
(#set! injection.language "sql")

(gsx_template) @injection.content
(#set! injection.language "gosx")

(selena_shader) @injection.content
(#set! injection.language "selena")

(elio_kernel) @injection.content
(#set! injection.language "elio")

(regex_literal) @injection.content
(#set! injection.language "regex")
