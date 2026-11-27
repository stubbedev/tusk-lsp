package diagnostics

import (
	"context"
	"log"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Tusk-PHP/lsp/internal/checks"
	"github.com/Tusk-PHP/lsp/internal/config"
	frameworklaravel "github.com/Tusk-PHP/lsp/internal/framework/laravel"
	"github.com/Tusk-PHP/lsp/internal/framework/laravel/blade"
	"github.com/Tusk-PHP/lsp/internal/parser"
	"github.com/Tusk-PHP/lsp/internal/rule"
	"github.com/Tusk-PHP/lsp/internal/strict"
	"github.com/Tusk-PHP/lsp/internal/symbols"
	"github.com/Tusk-PHP/lsp/internal/textpos"
	"github.com/Tusk-PHP/lsp/internal/workspace"
)

type Provider struct {
	index     *symbols.Index
	framework string
	rootPath  string
	logger    *log.Logger
	settings  atomic.Pointer[settings]

	// TypeResolver resolves the type of a PHP expression for redundant nullsafe checks.
	// Set by the LSP server after initialization.
	TypeResolver checks.TypeResolver

	// BuilderModelResolver resolves the Eloquent model FQN from a builder chain.
	// Set by the LSP server after initialization.
	BuilderModelResolver checks.ModelResolverFunc

	// BuilderMemberChecker validates columns/relations on models.
	// Set by the LSP server after initialization.
	BuilderMemberChecker checks.MemberChecker

	// Authorization and AuthNames check the Gate abilities and middleware
	// names a Laravel app uses. Set by the server for a Laravel app.
	Authorization *frameworklaravel.Authorization
	AuthNames     checks.AuthNames

	Profile func() symbols.BuiltinProfile

	// Blade checks a Blade view's own structure and the views it names. Set
	// by the server after initialization.
	Blade *blade.Features
	// ViewTypes types the variables Blade views receive, and says when all
	// of them are known. Set by the server for a Laravel app.
	ViewTypes *frameworklaravel.ViewTypes

	mu          sync.RWMutex
	toolResults map[string][]Diagnostic
	toolRuns    map[string]*toolRun
	saveResults map[string]savedFindings
	saveGen     uint64
}

type toolRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type savedFindings struct {
	source   string
	diags    []Diagnostic
	gen      uint64
	settings *settings
}

func NewProvider(index *symbols.Index, framework, rootPath string, logger *log.Logger, cfg *config.Config) *Provider {
	p := &Provider{
		index:       index,
		framework:   framework,
		rootPath:    rootPath,
		logger:      logger,
		toolResults: make(map[string][]Diagnostic),
		toolRuns:    make(map[string]*toolRun),
		saveResults: make(map[string]savedFindings),
	}
	p.SetConfig(cfg)
	return p
}

type settings struct {
	cfg     *config.Config
	phpstan *phpstanRunner
	pint    *pintRunner
}

func (s *settings) sameTools(other *settings) bool {
	return *s.phpstan == *other.phpstan && *s.pint == *other.pint
}

func (p *Provider) SetConfig(cfg *config.Config) {
	if current := p.settings.Load(); current != nil && current.cfg == cfg {
		return
	}
	next := &settings{cfg: cfg, phpstan: newPHPStanRunner(p.rootPath, cfg, p.logger), pint: newPintRunner(p.rootPath, cfg, p.logger)}
	prev := p.settings.Swap(next)
	if prev == nil || prev.sameTools(next) {
		return
	}
	p.mu.Lock()
	clear(p.toolResults)
	p.stopToolRunsLocked()
	p.mu.Unlock()
}

// Analyze runs fast static checks and merges cached external tool results.
// Called on every file change — only includes lightweight checks.
func (p *Provider) Analyze(uri, source string) []Diagnostic {
	return p.analyze(uri, source, false)
}

// AnalyzeAll returns what Analyze does plus the on-save rules' findings for
// this source, computed now and not cached: for one-shot runs over files on
// disk, such as `tusk-php check` and the MCP diagnostics tool, where every
// file counts as saved.
func (p *Provider) AnalyzeAll(uri, source string) []Diagnostic {
	return p.analyze(uri, source, true)
}

func (p *Provider) analyze(uri, source string, withSaveRules bool) []Diagnostic {
	cfg := p.settings.Load().cfg
	var diags []Diagnostic
	shared := &checks.Shared{}
	if workspace.IsBlade(uri) {
		// A Blade view is checked through the PHP it contains, and only what
		// is found in that PHP is reported, at its place in the view.
		in := p.ViewTypes.For(uri)
		doc := blade.CompileWith(source, blade.CompileOptions{Vars: in.BladeVars(), Defined: in.Complete, Custom: p.bladeCustom()})
		diags = toTemplate(doc, p.analyzeNative(cfg, uri, doc.PHP, shared, doc, !in.Complete))
		diags = append(diags, p.analyzeBlade(cfg, source)...)
	} else {
		diags = p.analyzeNative(cfg, uri, source, shared, nil, workspace.IsTemplate(uri))
	}
	p.mu.RLock()
	if cached, ok := p.toolResults[uri]; ok {
		diags = append(diags, cached...)
	}
	if cached, ok := p.saveResults[uri]; ok && !withSaveRules {
		diags = append(diags, cached.diags...)
	}
	p.mu.RUnlock()
	if withSaveRules {
		diags = append(diags, p.saveDiagnostics(cfg, uri, source, shared)...)
	}

	// Soft-mode the unknown-* rules until the workspace + composer index has
	// completed at least once. The rules still ran (for testability), but their
	// findings depend on cross-file symbol presence and produce false positives
	// during the warm-up window.
	if p.index != nil && !p.index.Ready() {
		diags = filterOutCodes(diags, rule.UnknownClass, rule.UnknownFunction, rule.UnknownMember, rule.InvalidOverride)
	}

	return p.dropSuppressed(cfg, uri, source, shared, diags)
}

func (p *Provider) analyzeNative(cfg *config.Config, uri, source string, shared *checks.Shared, view *blade.Document, includedFile bool) []Diagnostic {
	rules := EditRules(p.ruleOptions(view, includedFile), shared)
	return toDiagnostics(cfg, p.runRules(cfg, uri, rules, shared.ParseFile(source, p.index.GrammarOf(uri)), source))
}

func (p *Provider) ruleOptions(view *blade.Document, includedFile bool) NativeRulesOptions {
	return NativeRulesOptions{
		TypeResolver:           p.TypeResolver,
		BuiltinUnavailableRule: p.BuiltinUnavailableRule(),
		BuilderModelResolver:   p.BuilderModelResolver,
		BuilderMemberChecker:   p.BuilderMemberChecker,
		Authorization:          p.Authorization,
		AuthNames:              p.AuthNames,
		BladePHP:               view != nil,
		BladeControlFlow:       view != nil && view.LaravelControlFlow,
		IncludedFile:           includedFile,
	}
}

func (p *Provider) BuiltinUnavailableRule() *checks.BuiltinUnavailableRule {
	if p.Profile == nil {
		return nil
	}
	profile := p.Profile()
	return &checks.BuiltinUnavailableRule{PHPVersion: profile.PHPVersion, Extensions: profile.Extensions}
}

func (p *Provider) runRules(cfg *config.Config, uri string, rules []checks.Rule, file *parser.FileNode, source string) []checks.Finding {
	var findings []checks.Finding
	for _, r := range rules {
		if slices.ContainsFunc(r.Codes(), cfg.IsRuleEnabled) {
			findings = append(findings, p.runRule(uri, r, file, source)...)
		}
	}
	return findings
}

func (p *Provider) runRule(uri string, r checks.Rule, file *parser.FileNode, source string) (findings []checks.Finding) {
	defer func() {
		if v := recover(); v != nil {
			p.logger.Printf("Panic in rule %v on %s: %v\n%s", r.Codes(), uri, v, debug.Stack())
			if strict.Enabled() {
				panic(v)
			}
			findings = nil
		}
	}()
	return r.Check(file, source, p.index)
}

func toDiagnostics(cfg *config.Config, findings []checks.Finding) []Diagnostic {
	diags := make([]Diagnostic, 0, len(findings))
	for _, f := range findings {
		if !cfg.IsRuleEnabled(f.Code) {
			continue
		}
		f.Severity = cfg.RuleSeverity(f.Code, f.Severity)
		diags = append(diags, findingToDiagnostic(f))
	}
	return diags
}

// bladeCustom returns the directives and conditionals the project
// registers with Blade.
func (p *Provider) bladeCustom() *blade.Custom {
	if p.Blade == nil || p.Blade.Custom == nil {
		return nil
	}
	return p.Blade.Custom()
}

func (p *Provider) analyzeBlade(cfg *config.Config, source string) []Diagnostic {
	if p.Blade == nil {
		return nil
	}
	found := p.Blade.Diagnose(source)
	if len(found) == 0 {
		return nil
	}
	lines := blade.NewLines(source)
	findings := make([]checks.Finding, 0, len(found))
	for _, d := range found {
		sl, sc := lines.Position(d.Span.Start)
		el, ec := lines.Position(d.Span.End)
		findings = append(findings, checks.Finding{
			StartLine: sl, StartCol: sc, EndLine: el, EndCol: ec,
			Severity: d.Severity, Code: d.Code, Message: d.Message,
		})
	}
	return toDiagnostics(cfg, findings)
}

// toTemplate moves diagnostics found in a Blade view's virtual PHP to the
// view. Those that start in generated PHP have no place in the view and are
// dropped.
func toTemplate(doc *blade.Document, diags []Diagnostic) []Diagnostic {
	out := diags[:0]
	for _, d := range diags {
		r := d.Range
		sl, sc, el, ec, ok := doc.TemplateRange(r.Start.Line, r.Start.Character, r.End.Line, r.End.Character)
		if !ok {
			continue
		}
		d.Range = textpos.Range{Start: textpos.Position{Line: sl, Character: sc}, End: textpos.Position{Line: el, Character: ec}}
		out = append(out, d)
	}
	return out
}

// AnalyzeOnSave runs heavier checks that need type resolution or model lookups.
// Called on file save only. Results are cached and merged into Analyze() output.
// Findings worked out under settings replaced meanwhile are worked out again.
func (p *Provider) AnalyzeOnSave(uri, source string) {
	for {
		current := p.settings.Load()
		diags := p.saveDiagnostics(current.cfg, uri, source, &checks.Shared{})
		p.mu.Lock()
		stored := p.storeSavedLocked(uri, source, diags, current)
		p.mu.Unlock()
		if stored {
			return
		}
	}
}

func (p *Provider) storeSavedLocked(uri, source string, diags []Diagnostic, under *settings) bool {
	if p.settings.Load() != under {
		return false
	}
	p.saveGen++
	p.saveResults[uri] = savedFindings{source: source, diags: diags, gen: p.saveGen, settings: under}
	return true
}

// saveDiagnostics runs the rules that wait for a save.
func (p *Provider) saveDiagnostics(cfg *config.Config, uri, source string, shared *checks.Shared) []Diagnostic {
	var doc *blade.Document
	if workspace.IsBlade(uri) {
		doc = blade.CompileWith(source, blade.CompileOptions{Vars: p.ViewTypes.For(uri).BladeVars(), Custom: p.bladeCustom()})
		source = doc.PHP
	}
	diags := toDiagnostics(cfg, p.runRules(cfg, uri, SaveRules(p.ruleOptions(doc, false), shared), shared.ParseFile(source, p.index.GrammarOf(uri)), source))
	if doc != nil {
		diags = toTemplate(doc, diags)
	}
	return diags
}

// RunTools runs the external analysis tools (PHPStan, Pint) on a saved
// file and caches their findings for later Analyze calls. A file has at most
// one run at a time: a new run stops the one in progress and waits for it to
// end. Tool findings describe the file on disk, so the newest run keeps its
// findings when it ends even if the editor's text changed meanwhile; a run
// stopped by ClearCache, StopTools or new tool settings keeps none.
// RunTools reports false only when a newer run for the file took over, which
// then sees the save through.
func (p *Provider) RunTools(uri, filePath string) bool {
	tools := p.settings.Load()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &toolRun{cancel: cancel, done: make(chan struct{})}
	defer close(run.done)
	p.mu.Lock()
	prev := p.toolRuns[uri]
	p.toolRuns[uri] = run
	p.mu.Unlock()
	if prev != nil {
		prev.cancel()
		<-prev.done
	}

	var toolDiags []Diagnostic
	if tools.phpstan.available() && ctx.Err() == nil {
		toolDiags = append(toolDiags, tools.phpstan.analyze(ctx, filePath)...)
	}
	if tools.pint.available() && ctx.Err() == nil {
		toolDiags = append(toolDiags, tools.pint.analyze(ctx, filePath)...)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.toolRuns[uri] != run {
		return false
	}
	delete(p.toolRuns, uri)
	if ctx.Err() == nil && p.settings.Load().sameTools(tools) {
		p.toolResults[uri] = toolDiags
	}
	return true
}

// StopTools stops every external tool run in progress; their findings are
// dropped.
func (p *Provider) StopTools() {
	p.mu.Lock()
	p.stopToolRunsLocked()
	p.mu.Unlock()
}

func (p *Provider) stopToolRunsLocked() {
	for _, run := range p.toolRuns {
		run.cancel()
	}
}

// ReanalyzeSaved works out the on-save rules' findings again, with the
// current settings, for every saved source whose findings were worked out
// under other settings. A result is replaced only if no newer save stored
// one meanwhile; one worked out under settings replaced meanwhile is worked
// out again.
func (p *Provider) ReanalyzeSaved() {
	for p.reanalyzeStale() {
	}
}

func (p *Provider) reanalyzeStale() bool {
	type saved struct {
		uri, source string
		gen         uint64
	}
	current := p.settings.Load()
	p.mu.RLock()
	var stale []saved
	for uri, found := range p.saveResults {
		if found.settings != current {
			stale = append(stale, saved{uri: uri, source: found.source, gen: found.gen})
		}
	}
	p.mu.RUnlock()
	for _, s := range stale {
		diags := p.saveDiagnostics(current.cfg, s.uri, s.source, &checks.Shared{})
		p.mu.Lock()
		if found, ok := p.saveResults[s.uri]; ok && found.gen == s.gen {
			p.storeSavedLocked(s.uri, s.source, diags, current)
		}
		p.mu.Unlock()
	}
	return len(stale) > 0
}

// ClearCache removes cached tool results for a URI and stops its tool run.
func (p *Provider) ClearCache(uri string) {
	p.mu.Lock()
	if run := p.toolRuns[uri]; run != nil {
		run.cancel()
	}
	delete(p.toolResults, uri)
	delete(p.saveResults, uri)
	p.mu.Unlock()
}

// filterOutCodes returns a new slice with all diagnostics whose Code matches
// one of the provided codes removed. It reuses the backing array of diags when
// possible to avoid an allocation in the common (no-op) case where the slice is
// already empty.
func filterOutCodes(diags []Diagnostic, codes ...rule.Code) []Diagnostic {
	if len(diags) == 0 {
		return diags
	}
	skip := make(map[string]bool, len(codes))
	for _, c := range codes {
		skip[string(c)] = true
	}
	out := diags[:0]
	for _, d := range diags {
		if !skip[d.Code] {
			out = append(out, d)
		}
	}
	return out
}

func findingToDiagnostic(f checks.Finding) Diagnostic {
	d := Diagnostic{
		Range: textpos.Range{
			Start: textpos.Position{Line: f.StartLine, Character: f.StartCol},
			End:   textpos.Position{Line: f.EndLine, Character: f.EndCol},
		},
		Severity: f.Severity,
		Source:   string(rule.SourceTusk),
		Message:  f.Message,
		Code:     string(f.Code),
	}
	d.Tags = append(d.Tags, f.Tags...)
	return d
}

// NativeFindings returns what every native rule finds in a PHP file's
// source, with nothing filtered by the configuration or suppressed: the raw
// findings introspection shows.
func (p *Provider) NativeFindings(uri, source string) []checks.Finding {
	shared := &checks.Shared{}
	rules := NativeRules(p.ruleOptions(nil, false), shared)
	return checks.CheckFile(shared.ParseFile(source, p.index.GrammarOf(uri)), source, p.index, rules)
}
