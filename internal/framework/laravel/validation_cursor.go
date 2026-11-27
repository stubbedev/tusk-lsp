package laravel

import (
	"strings"

	"github.com/Tusk-PHP/lsp/internal/parser"
	"github.com/Tusk-PHP/lsp/internal/php/ast"
	"github.com/Tusk-PHP/lsp/internal/php/lexer"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/resolve"
	"github.com/Tusk-PHP/lsp/internal/symbols"
	"github.com/Tusk-PHP/lsp/internal/textpos"
)

// ValidationRuleSlot is the rule under the cursor in a validation rule
// string.
type ValidationRuleSlot struct {
	// Name is the rule's name as written.
	Name string
	// Typed is the part of the name before the cursor.
	Typed string
	// InName says whether the cursor is in the name rather than in its
	// parameters.
	InName bool
	// HasParameters says whether a `:` follows the name.
	HasParameters bool
	// NameRange is the name's range, TypedRange from its start to the cursor.
	NameRange, TypedRange textpos.Range
}

// ValidationSyntaxOf answers ValidationSyntax for file from the index and
// the resolver.
func ValidationSyntaxOf(index *symbols.Index, r *resolve.Resolver, file *parser.FileNode) ValidationSyntax {
	return ValidationSyntax{
		ClassName: func(name string) string { return r.ResolveClassName(name, file) },
		ExprClass: func(e ast.Expr) string { return r.ReceiverNodeType(file, e).BaseFQN() },
		IsSubtype: index.IsSubtypeOf,
	}
}

// MayValidate reports whether a file's tokens name a call, method,
// property or attribute that takes validation rules, so a file without one
// is never parsed for them.
func MayValidate(tokens []lexer.Token, src string) bool {
	for _, t := range tokens {
		text := t.Text(src)
		switch t.Kind {
		case token.Identifier:
			switch strings.ToLower(text) {
			case "validate", "validatewithbag", "validateonly", "validator", "rules", "rule":
				return true
			}
		case token.Variable:
			if text == "$rules" {
				return true
			}
		}
	}
	return false
}

// ValidationRuleSlotAt returns the rule under the cursor when it is in a
// validation rule string of tree, src's syntax tree.
func ValidationRuleSlotAt(src string, tree *ast.File, pos textpos.Position, syn ValidationSyntax) (ValidationRuleSlot, bool) {
	starts := lineStarts(src)
	if pos.Line < 0 || pos.Line >= len(starts) {
		return ValidationRuleSlot{}, false
	}
	offset := starts[pos.Line] + pos.Character
	if offset > len(src) {
		return ValidationRuleSlot{}, false
	}
	_, seg, ok := ValidationRuleAt(src, tree, syn, uint32(offset))
	if !ok {
		return ValidationRuleSlot{}, false
	}
	at := uint32(offset)
	slot := ValidationRuleSlot{
		Name:          seg.Name(src),
		InName:        at <= seg.NameEnd,
		HasParameters: seg.NameEnd < seg.End,
		NameRange:     textpos.Range{Start: offsetPosition(starts, int(seg.Start)), End: offsetPosition(starts, int(seg.NameEnd))},
	}
	if slot.InName {
		slot.Typed = src[seg.Start:at]
		slot.TypedRange = textpos.Range{Start: slot.NameRange.Start, End: pos}
	}
	return slot, true
}
