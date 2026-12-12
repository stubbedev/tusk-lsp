package sourcectx

import (
	"sort"

	"github.com/Tusk-PHP/lsp/internal/php/lexer"
	phpparser "github.com/Tusk-PHP/lsp/internal/php/parser"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/protocol"
)

// The functions here read a document's code tokens: its tokens without
// whitespace and comments, so the token before or after one is the one next
// to it in the slice. An interpolated string is in them as its parts, so the
// code inside `{$…}` reads like any other.

// isCalled reports whether the name ending at end is followed by its
// arguments: a function, method or static call, not `new X(`, a declaration
// or a name inside an attribute.
func isCalled(tokens []lexer.Token, end uint32) bool {
	name := nameEndingAt(tokens, end)
	if name < 0 || name+1 >= len(tokens) || tokens[name+1].Kind != token.LeftParen {
		return false
	}
	if declaresName(tokens, name) || name > 0 && tokens[name-1].Kind == token.New {
		return false
	}
	return !inAttribute(tokens, name)
}

// isDeclared reports whether the name ending at end is the one a function or
// method declaration gives, `function name(` or `function &name(`.
func isDeclared(tokens []lexer.Token, end uint32) bool {
	name := nameEndingAt(tokens, end)
	return name >= 0 && declaresName(tokens, name)
}

func declaresName(tokens []lexer.Token, name int) bool {
	if lexer.IsQualifiedName(tokens[name].Kind) {
		return false
	}
	prev := name - 1
	if prev >= 0 && lexer.IsAmpersand(tokens[prev].Kind) {
		prev--
	}
	return prev >= 0 && (tokens[prev].Kind == token.Function || tokens[prev].Kind == token.Fn)
}

// nameEndingAt is the index of the name token that ends at end, or -1.
func nameEndingAt(tokens []lexer.Token, end uint32) int {
	i := sort.Search(len(tokens), func(i int) bool { return tokens[i].End >= end })
	if i == len(tokens) || tokens[i].End != end || !isName(tokens, i) {
		return -1
	}
	return i
}

// isName reports whether tokens[i] is a name (see lexer.IsName).
func isName(tokens []lexer.Token, i int) bool {
	prev := token.Invalid
	if i > 0 {
		prev = tokens[i-1].Kind
	}
	return lexer.IsName(tokens[i].Kind, prev)
}

func inAttribute(tokens []lexer.Token, i int) bool {
	depth := 0
	for k := i - 1; k >= 0; k-- {
		switch tokens[k].Kind {
		case token.RightBracket, token.RightParen:
			depth++
		case token.LeftParen, token.LeftBracket:
			if depth > 0 {
				depth--
			}
		case token.Attribute:
			if depth == 0 {
				return true
			}
			depth--
		case token.Semicolon, token.LeftBrace, token.RightBrace, token.CurlyOpen, token.DollarOpenCurlyBraces, token.CloseTag:
			return false
		}
	}
	return false
}

// Call is the call whose arguments a position is in. The name before its
// parenthesis is either Callee, the cursor context there, or for
// `new class(…)` the anonymous class AnonymousClass names.
type Call struct {
	Callee         *CursorContext
	AnonymousClass string
	Argument       int
	Named          string
}

// CallAt finds the call pos is in the arguments of, and which argument that
// is.
func CallAt(uri, source string, pos protocol.Position, grammars phpparser.GrammarRange) (Call, bool) {
	return NewDocument(uri, source, grammars).CallAt(pos)
}

// CallAt is the package's CallAt on an already parsed document.
func (doc *Document) CallAt(pos protocol.Position) (Call, bool) {
	tokens := doc.codeTokens()
	found, ok := callTokensAt(tokens, doc.offset(pos))
	if !ok {
		return Call{}, false
	}
	call := Call{Argument: found.argument, Named: doc.namedArgument(tokens, found)}
	tok := tokens[found.callee]
	switch {
	case isName(tokens, found.callee), tok.Kind == token.Static && constructs(tokens, found.callee):
		call.Callee = doc.At(doc.Position(tok.End - uint32(len(lexer.LastSegment(tok.Text(doc.source))))))
		return call, call.Callee != nil
	case tok.Kind == token.Class && constructs(tokens, found.callee):
		at := doc.Position(tok.Start)
		call.AnonymousClass = doc.file.AnonymousClassNameAt(at.Line, at.Character)
		return call, call.AnonymousClass != ""
	}
	return Call{}, false
}

// constructs reports whether tokens[i] follows `new`, or for an anonymous
// class `new readonly`.
func constructs(tokens []lexer.Token, i int) bool {
	prev := i - 1
	if prev >= 0 && tokens[prev].Kind == token.Readonly && tokens[i].Kind == token.Class {
		prev--
	}
	return prev >= 0 && tokens[prev].Kind == token.New
}

// namedArgument is the name of the argument the cursor is in when it is
// written `name: …`, "" otherwise.
func (doc *Document) namedArgument(tokens []lexer.Token, found callTokens) string {
	start, depth := found.open, 0
	for i := found.open + 1; i < found.cursor; i++ {
		switch {
		case opensBracket(tokens[i].Kind):
			depth++
		case closesBracket(tokens[i].Kind):
			depth--
		case tokens[i].Kind == token.Comma && depth == 0:
			start = i
		}
	}
	name := start + 1
	if name+1 >= found.cursor || !tokens[name].Kind.IsSemiReserved() || tokens[name+1].Kind != token.Colon {
		return ""
	}
	return tokens[name].Text(doc.source)
}

func opensBracket(kind token.Kind) bool {
	switch kind {
	case token.LeftParen, token.LeftBracket, token.LeftBrace, token.Attribute, token.CurlyOpen, token.DollarOpenCurlyBraces:
		return true
	}
	return false
}

func closesBracket(kind token.Kind) bool {
	return kind == token.RightParen || kind == token.RightBracket || kind == token.RightBrace
}

// CalledVariableAt finds the call pos is in the arguments of when what is
// called is a variable, `$fn(…)`: the variable's name and position, and
// which argument pos is in. A dynamic member call (`$obj->$name(…)`,
// `Foo::$name(…)`) and `new $class(…)` don't count.
func (doc *Document) CalledVariableAt(pos protocol.Position) (name string, at protocol.Position, argument int, ok bool) {
	tokens := doc.codeTokens()
	found, ok := callTokensAt(tokens, doc.offset(pos))
	if !ok || tokens[found.callee].Kind != token.Variable {
		return "", protocol.Position{}, 0, false
	}
	if prev := found.callee - 1; prev >= 0 {
		switch tokens[prev].Kind {
		case token.ObjectOperator, token.NullsafeObjectOperator, token.DoubleColon, token.New:
			return "", protocol.Position{}, 0, false
		}
	}
	tok := tokens[found.callee]
	return tok.Text(doc.source), doc.Position(tok.Start), found.argument, true
}

// callTokens locates a call in a file's code tokens: the token right before
// its `(`, the `(` itself, the first token that ends after the cursor, and
// which argument the cursor is in.
type callTokens struct {
	callee, open, cursor, argument int
}

func callTokensAt(tokens []lexer.Token, off uint32) (callTokens, bool) {
	cursor := sort.Search(len(tokens), func(i int) bool { return tokens[i].End > off })
	depth, argument := 0, 0
	for k := cursor - 1; k >= 0; k-- {
		switch tokens[k].Kind {
		case token.RightParen, token.RightBracket, token.RightBrace:
			depth++
		case token.LeftBracket, token.Attribute:
			if depth > 0 {
				depth--
				continue
			}
			argument = 0
		case token.LeftBrace, token.CurlyOpen, token.DollarOpenCurlyBraces:
			if depth == 0 {
				return callTokens{}, false
			}
			depth--
		case token.LeftParen:
			if depth > 0 {
				depth--
				continue
			}
			if k == 0 {
				return callTokens{}, false
			}
			return callTokens{callee: k - 1, open: k, cursor: cursor, argument: argument}, true
		case token.Comma:
			if depth == 0 {
				argument++
			}
		case token.Semicolon, token.CloseTag:
			if depth == 0 {
				return callTokens{}, false
			}
		}
	}
	return callTokens{}, false
}
