package sourcectx

import (
	"sort"
	"strings"

	"github.com/Tusk-PHP/lsp/internal/parser"
	"github.com/Tusk-PHP/lsp/internal/php/ast"
	"github.com/Tusk-PHP/lsp/internal/php/lexer"
	phpparser "github.com/Tusk-PHP/lsp/internal/php/parser"
	"github.com/Tusk-PHP/lsp/internal/php/token"
	"github.com/Tusk-PHP/lsp/internal/protocol"
	"github.com/Tusk-PHP/lsp/internal/resolve"
	"github.com/Tusk-PHP/lsp/internal/symbols"
)

type ContextSymbolKind string

const (
	ContextSymbolUnknown    ContextSymbolKind = "unknown"
	ContextSymbolIdentifier ContextSymbolKind = "identifier"
	ContextSymbolVariable   ContextSymbolKind = "variable"
)

type AccessKind string

const (
	AccessNone     AccessKind = "none"
	AccessInstance AccessKind = "instance"
	AccessNullsafe AccessKind = "nullsafe"
	AccessStatic   AccessKind = "static"
)

type ScopeKind string

const (
	ScopeUnknown  ScopeKind = "unknown"
	ScopeFunction ScopeKind = "function"
	ScopeMethod   ScopeKind = "method"
	ScopeClosure  ScopeKind = "closure"
)

type Scope struct {
	Kind       ScopeKind
	Name       string
	ClassFQN   string
	MethodName string
	StartLine  int
	EndLine    int
}

type NameContext struct {
	URI          string
	Position     protocol.Position
	SymbolText   string
	SymbolKind   ContextSymbolKind
	AccessKind   AccessKind
	Member       Member
	EnclosingFQN string
	WordRange    protocol.Range
	Line         string
	Offset       uint32
	File         *parser.FileNode
	Called       bool
	FunctionCall bool
	Callback     *Callback
	Declared     bool
	// InString says whether the cursor is inside a string literal, between
	// its quotes.
	InString bool
}

type CursorContext struct {
	NameContext
	Scope  *Scope
	NewUse UseSite
}

// ScopeMethod returns the class and method the cursor is in, or "" when
// it is in neither.
func (c *CursorContext) ScopeMethod() (class, method string) {
	if c == nil || c.Scope == nil || c.Scope.Kind != ScopeMethod {
		return "", ""
	}
	return c.Scope.ClassFQN, c.Scope.MethodName
}

func (c *CursorContext) Name() *NameContext {
	if c == nil {
		return nil
	}
	return &c.NameContext
}

func (c *CursorContext) CallArg() (ast.CallArg, bool) {
	return ast.CallArgAt(c.File.Tree, c.File.Source, c.Offset)
}

func (c *CursorContext) StringDim() (ast.StringDim, bool) {
	return ast.StringDimAt(c.File.Tree, c.File.Source, c.Offset)
}

func (c *CursorContext) NameSlot() (ast.NameSlot, bool) {
	return ast.NameSlotAt(c.File.Tree, c.File.Source, c.Offset)
}

func (c *NameContext) MemberAccess() resolve.MemberAccess {
	return resolve.MemberAccessOf(c.Called, c.AccessKind == AccessStatic, c.SymbolText)
}

type Member struct {
	Access ast.Expr
	Filter string
	Call   bool
}

type Document struct {
	uri     string
	source  string
	lines   []string
	offsets ast.Lines
	tree    *ast.File
	file    *parser.FileNode
	views   blockViews
	fqns    map[*ast.Identifier]string
	tokens  []lexer.Token
	code    []lexer.Token
}

func NewDocument(uri, source string, grammars phpparser.GrammarRange) *Document {
	tree := parser.ParseTreeIn(source, grammars)
	return documentOf(uri, source, tree, parser.FileNodeOf(source, tree))
}

// IndexedDocument is the document for source, built from the parse the index
// keeps of it when source is the text idx last indexed for uri, and parsed as
// NewDocument does otherwise. Every request on an open file reads it here.
func IndexedDocument(idx *symbols.Index, uri, source string) *Document {
	tree, file := IndexedTree(idx, uri, source)
	return documentOf(uri, source, tree, file)
}

// IndexedFile is the declarations of IndexedDocument(idx, uri, source).
func IndexedFile(idx *symbols.Index, uri, source string) *parser.FileNode {
	_, file := IndexedTree(idx, uri, source)
	return file
}

// IndexedTree is the syntax tree and declarations of IndexedDocument(idx,
// uri, source).
func IndexedTree(idx *symbols.Index, uri, source string) (*ast.File, *parser.FileNode) {
	if tree, file, ok := idx.IndexedParse(uri, source); ok {
		return tree, file
	}
	tree := parser.ParseTreeIn(source, idx.GrammarOf(uri))
	file := parser.FileNodeOf(source, tree)
	idx.KeepParse(uri, source, tree, file)
	return tree, file
}

func documentOf(uri, source string, tree *ast.File, file *parser.FileNode) *Document {
	return &Document{uri: uri, source: source, offsets: ast.NewLines(source), tree: tree, file: file, views: blockViews{file: file}}
}

// Tokens returns the document's tokens, trivia included, lexed once. They
// are read in the newest grammar, whatever version the tree was parsed in,
// so that code being written reads as it will once it parses (an unclosed
// `#[` is an attribute, not a PHP 7 comment), and a snippet without an open
// tag is code. Read them, don't change them.
func (d *Document) Tokens() []lexer.Token {
	if d.tokens == nil {
		d.tokens = lexer.LexSource(d.source, token.Latest)
	}
	return d.tokens
}

// codeTokens are the document's tokens without whitespace and comments.
func (d *Document) codeTokens() []lexer.Token {
	if d.code == nil {
		d.code = lexer.Significant(d.Tokens())
	}
	return d.code
}

// Lines returns the document's source split into lines. Read them, don't
// change them.
func (d *Document) Lines() []string {
	if d.lines == nil {
		d.lines = strings.Split(d.source, "\n")
	}
	return d.lines
}

// line is the text of the document's line i, without its newline.
func (d *Document) line(i int) string {
	end := uint32(len(d.source))
	if i+1 < len(d.offsets) {
		end = d.offsets[i+1] - 1
	}
	return d.source[d.offsets[i]:end]
}

// Position is where offset is in the document.
func (d *Document) Position(offset uint32) protocol.Position {
	line, character := d.offsets.Position(offset)
	return protocol.Position{Line: line, Character: character}
}

func (d *Document) offset(pos protocol.Position) uint32 {
	return offsetOf(d.source, d.offsets, pos)
}

func (d *Document) URI() string {
	return d.uri
}

func (d *Document) File() *parser.FileNode {
	return d.file
}

func Analyze(idx *symbols.Index, uri, source string, pos protocol.Position) *CursorContext {
	return IndexedDocument(idx, uri, source).At(pos)
}

func (d *Document) At(pos protocol.Position) *CursorContext {
	name, at := d.nameAt(pos)
	if name == nil {
		return nil
	}
	return &CursorContext{NameContext: *name, Scope: at.scope(), NewUse: useSitesOf(d.source, d.offsets, d.tree).at(at.offset)}
}

func (d *Document) NameAt(pos protocol.Position) *NameContext {
	name, _ := d.nameAt(pos)
	return name
}

func (d *Document) nameAt(pos protocol.Position) (*NameContext, cursorDeclarations) {
	if pos.Line < 0 || pos.Line >= len(d.offsets) {
		return nil, cursorDeclarations{}
	}
	line := d.line(pos.Line)
	word, wordRange := wordAtLine(line, pos)
	at := d.declarationsAt(pos)
	off := at.offset
	accessKind, member := memberAt(d.tree, d.source, off)
	var called, declared bool
	var callback *Callback
	if word != "" {
		tokens, start, end := d.codeTokens(), d.offset(wordRange.Start), d.offset(wordRange.End)
		called, declared = isCalled(tokens, end), isDeclared(tokens, end)
		callback = d.callbackAt(tokens, start, end)
	}
	return &NameContext{
		URI:          d.uri,
		Position:     pos,
		SymbolText:   word,
		SymbolKind:   classifySymbolKind(word),
		AccessKind:   accessKind,
		Member:       member,
		EnclosingFQN: at.classFQN,
		WordRange:    wordRange,
		Line:         line,
		Offset:       off,
		File:         d.views.at(at.ns, pos),
		Called:       called,
		FunctionCall: called && accessKind == AccessNone,
		Callback:     callback,
		Declared:     declared,
		InString:     inString(d.Tokens(), off),
	}, at
}

// inString reports whether offset is inside a string literal: within the
// quotes of a single-quoted string, its own text, a double-quoted string's
// text or a heredoc's body, and not in a variable interpolated into one.
func inString(tokens []lexer.Token, offset uint32) bool {
	var open uint32
	inQuotes := false
	for _, t := range tokens {
		if t.Start > offset {
			break
		}
		if inQuotes && t.Kind == token.Variable && offset < t.End {
			return false
		}
		switch t.Kind {
		case token.ConstantString:
			// The token spans its quotes.
			if t.Start < offset && offset < t.End {
				return true
			}
		case token.EncapsedAndWhitespace:
			if t.Start <= offset && offset < t.End {
				return true
			}
		case token.StartHeredoc:
			inQuotes, open = true, t.End
		case token.EndHeredoc:
			if inQuotes && open <= offset && offset <= t.Start {
				return true
			}
			inQuotes = false
		case token.DoubleQuote, token.Backtick:
			if inQuotes {
				if open <= offset && offset <= t.Start {
					return true
				}
				inQuotes = false
				continue
			}
			inQuotes, open = true, t.End
		}
	}
	return inQuotes && open <= offset
}

func WordAt(source string, pos protocol.Position) (string, protocol.Range) {
	lines := strings.Split(source, "\n")
	if pos.Line < 0 || pos.Line >= len(lines) {
		return "", protocol.Range{}
	}
	return wordAtLine(lines[pos.Line], pos)
}

func wordAtLine(line string, pos protocol.Position) (string, protocol.Range) {
	if pos.Character > len(line) {
		return "", protocol.Range{}
	}

	ch := pos.Character
	if ch < len(line) && line[ch] == '$' {
		start := ch
		end := ch + 1
		for end < len(line) && resolve.IsWordChar(line[end]) {
			end++
		}
		if end > start+1 {
			return line[start:end], protocol.Range{
				Start: protocol.Position{Line: pos.Line, Character: start},
				End:   protocol.Position{Line: pos.Line, Character: end},
			}
		}
		return "", protocol.Range{}
	}

	start := pos.Character
	for start > 0 && resolve.IsWordChar(line[start-1]) {
		start--
	}
	if start > 0 && line[start-1] == '$' {
		start--
	}
	end := pos.Character
	for end < len(line) && resolve.IsWordChar(line[end]) {
		end++
	}
	if start >= end {
		return "", protocol.Range{}
	}
	return line[start:end], protocol.Range{
		Start: protocol.Position{Line: pos.Line, Character: start},
		End:   protocol.Position{Line: pos.Line, Character: end},
	}
}

func Offset(source string, pos protocol.Position) uint32 {
	return offsetOf(source, ast.NewLines(source), pos)
}

func memberAt(tree *ast.File, src string, off uint32) (AccessKind, Member) {
	access := ast.MemberAccessAt(tree, off)
	_, name, static := ast.MemberAccess(access)
	if access == nil {
		return AccessNone, Member{}
	}
	m := Member{Access: access}
	if span := name.Bounds(); span.Start < off {
		m.Filter = src[span.Start:min(off, span.End)]
	}
	switch access := access.(type) {
	case *ast.MethodCall:
		m.Call = name.Bounds().Start <= off
		if access.Nullsafe {
			return AccessNullsafe, m
		}
	case *ast.StaticCall:
		m.Call = name.Bounds().Start <= off
	case *ast.PropertyFetch:
		if access.Nullsafe {
			return AccessNullsafe, m
		}
	}
	if static {
		return AccessStatic, m
	}
	return AccessInstance, m
}

func classifySymbolKind(word string) ContextSymbolKind {
	if strings.HasPrefix(word, "$") {
		return ContextSymbolVariable
	}
	if word != "" {
		return ContextSymbolIdentifier
	}
	return ContextSymbolUnknown
}

type cursorDeclarations struct {
	doc      *Document
	pos      protocol.Position
	offset   uint32
	ns       *parser.NamespaceNode
	classFQN string
	scoped   ast.Node
	scopeFQN string
}

func (d *Document) declarationsAt(pos protocol.Position) cursorDeclarations {
	at := cursorDeclarations{doc: d, pos: pos, offset: offsetOf(d.source, d.offsets, pos), ns: d.file.NamespaceAt(pos.Line, pos.Character)}
	for _, stmt := range d.tree.Stmts {
		if stmt.Bounds().Start > at.offset {
			break
		}
		at.enclose(stmt)
	}
	return at
}

func (at *cursorDeclarations) enclose(n ast.Node) {
	if span := n.Bounds(); at.offset < span.Start || at.offset > span.End {
		return
	}
	switch n := n.(type) {
	case *ast.ClassDecl:
		if n.Name == nil {
			at.enterAnonymousClass(n)
		} else {
			at.enterClass(n.Name)
		}
		at.encloseAttributes(n.Attrs)
		if n.Args != nil {
			at.enclose(n.Args)
		}
		at.encloseMembers(n.Members)
		return
	case *ast.InterfaceDecl:
		at.enterClass(n.Name)
		at.encloseAttributes(n.Attrs)
		at.encloseMembers(n.Members)
		return
	case *ast.TraitDecl:
		at.enterClass(n.Name)
		at.encloseAttributes(n.Attrs)
		at.encloseMembers(n.Members)
		return
	case *ast.EnumDecl:
		at.enterClass(n.Name)
		at.encloseAttributes(n.Attrs)
		at.encloseMembers(n.Members)
		return
	case *ast.Method, *ast.FunctionDecl, *ast.Closure, *ast.ArrowFunction:
		at.scoped, at.scopeFQN = n, at.classFQN
	}
	ast.Children(n, at.enclose)
}

func (at *cursorDeclarations) encloseAttributes(groups []*ast.AttributeGroup) {
	for _, group := range groups {
		if group != nil {
			at.enclose(group)
		}
	}
}

func (at *cursorDeclarations) encloseMembers(members []ast.Member) {
	i := sort.Search(len(members), func(i int) bool { return members[i].Bounds().End >= at.offset })
	for ; i < len(members) && members[i].Bounds().Start <= at.offset; i++ {
		at.enclose(members[i])
	}
}

func (at *cursorDeclarations) scope() *Scope {
	switch n := at.scoped.(type) {
	case *ast.Method:
		scope := &Scope{Kind: ScopeMethod, ClassFQN: at.scopeFQN, StartLine: at.line(n.Start), EndLine: at.endLine(n.Span)}
		if n.Name != nil {
			scope.Name = n.Name.Text(at.doc.source)
			scope.MethodName = scope.Name
			scope.StartLine = at.line(n.Name.Start)
		}
		return scope
	case *ast.FunctionDecl:
		return &Scope{Kind: ScopeFunction, Name: n.Name.Text(at.doc.source), StartLine: at.line(n.Name.Start), EndLine: at.endLine(n.Span)}
	case *ast.Closure, *ast.ArrowFunction:
		span := n.Bounds()
		return &Scope{Kind: ScopeClosure, ClassFQN: at.scopeFQN, StartLine: at.line(span.Start), EndLine: at.endLine(span)}
	}
	return nil
}

func (at *cursorDeclarations) enterClass(name *ast.Identifier) {
	at.classFQN = ""
	at.scoped = nil
	if name == nil {
		return
	}
	at.classFQN = at.doc.classFQN(at.ns, name)
}

func (d *Document) classFQN(ns *parser.NamespaceNode, name *ast.Identifier) string {
	if fqn, ok := d.fqns[name]; ok {
		return fqn
	}
	fqn := name.Text(d.source)
	if ns != nil && ns.Name != "" {
		fqn = ns.Name + "\\" + fqn
	}
	if d.fqns == nil {
		d.fqns = make(map[*ast.Identifier]string)
	}
	d.fqns[name] = fqn
	return fqn
}

func (at *cursorDeclarations) enterAnonymousClass(decl *ast.ClassDecl) {
	anon := at.doc.file.AnonymousClassAt(at.pos.Line, at.pos.Character)
	if anon == nil {
		return
	}
	line, col := at.doc.offsets.Position(decl.Start)
	if anon.StartLine < line || anon.StartLine == line && anon.StartCol < col {
		return
	}
	at.classFQN = anon.FullName
	at.scoped = nil
}

func (at *cursorDeclarations) line(offset uint32) int {
	line, _ := at.doc.offsets.Position(offset)
	return line
}

func (at *cursorDeclarations) endLine(span ast.Span) int {
	return at.line(max(span.End, span.Start+1) - 1)
}

func offsetOf(src string, lines ast.Lines, pos protocol.Position) uint32 {
	off, _ := lines.Offset(pos.Line, pos.Character, len(src))
	return off
}

func importsBefore(uses []parser.UseNode, line, character int) []parser.UseNode {
	end := sort.Search(len(uses), func(i int) bool {
		return uses[i].StartLine > line || uses[i].StartLine == line && uses[i].StartCol > character
	})
	return uses[:end:end]
}
