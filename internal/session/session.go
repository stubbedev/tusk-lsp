// Package session builds and connects the analysis for a project once, for
// every transport: the language server, the MCP server and the CLI get their
// diagnostics and editor features through a Session, and none of them
// builds rules or wires resolvers between those providers itself. A transport
// adds only what is its own, such as client capabilities.
package session

import (
	"context"
	"io"
	"log"

	"github.com/Tusk-PHP/lsp/internal/analyzer"
	"github.com/Tusk-PHP/lsp/internal/checks"
	"github.com/Tusk-PHP/lsp/internal/completion"
	"github.com/Tusk-PHP/lsp/internal/config"
	"github.com/Tusk-PHP/lsp/internal/container"
	"github.com/Tusk-PHP/lsp/internal/diagnostics"
	frameworklaravel "github.com/Tusk-PHP/lsp/internal/framework/laravel"
	"github.com/Tusk-PHP/lsp/internal/framework/laravel/blade"
	frameworksymfony "github.com/Tusk-PHP/lsp/internal/framework/symfony"
	"github.com/Tusk-PHP/lsp/internal/hover"
	"github.com/Tusk-PHP/lsp/internal/inlayhint"
	"github.com/Tusk-PHP/lsp/internal/models"
	"github.com/Tusk-PHP/lsp/internal/symbols"
	"github.com/Tusk-PHP/lsp/internal/workspace"
)

// Options say how a session reads files and where it logs.
type Options struct {
	// Read returns a file's source by URI: the editor's unsaved buffer when
	// it has one, else the file on disk. Blade views read the components
	// they use through it. Nil reads from disk.
	Read func(uri string) string
	// Logger receives the workspace build's messages, the external tools'
	// output (PHPStan, Pint) and the failures of native rules. Nil discards
	// them.
	Logger *log.Logger
}

func (o Options) logger() *log.Logger {
	if o.Logger == nil {
		return log.New(io.Discard, "", 0)
	}
	return o.Logger
}

// Session is the analysis wired over one workspace.
type Session struct {
	ws         *workspace.Bootstrapped
	diag       *diagnostics.Provider
	views      *frameworklaravel.Views
	providers  *frameworklaravel.Providers
	components *frameworklaravel.Components
	blade      *blade.Features
	viewTypes  *frameworklaravel.ViewTypes

	translations        *frameworklaravel.TranslationResolver
	symfonyTranslations *frameworksymfony.TranslationResolver
	completion          *completion.Provider
	hover               *hover.Provider
	inlayHint           *inlayhint.Provider
	analyzer            *analyzer.Analyzer
}

// New wires the analysis over ws, which may still be indexing: findings
// that depend on the whole index wait until it is ready.
func New(ws *workspace.Bootstrapped, opts Options) *Session {
	read := opts.Read
	if read == nil {
		read = readFile
	}
	logger := opts.logger()

	s := &Session{ws: ws}
	cfg := ws.Config()
	engine := container.NewEngine(ws.Index, ws.Container)

	s.diag = diagnostics.NewProvider(ws.Index, ws.Framework, ws.RootPath, logger, cfg)
	s.diag.ResolveTypes(ws.Container)
	s.diag.BuilderMemberChecker = diagnostics.NewIndexMemberChecker(ws.Index, ws.SchemaIsLive)
	s.diag.Profile = ws.Profile

	s.views = frameworklaravel.NewViews(ws.RootPath)
	s.providers = frameworklaravel.NewProviders(ws.RootPath, ws.Index)
	s.views.SetProviders(s.providers)
	s.components = frameworklaravel.NewComponents(ws.RootPath, ws.Index, s.providers, read)
	s.blade = &blade.Features{Views: s.views, Components: s.components, Read: read, Custom: s.providers.Custom}
	s.diag.Blade = s.blade
	if ws.ViewData != nil {
		s.viewTypes = &frameworklaravel.ViewTypes{
			Data:     ws.ViewData,
			Index:    ws.Index,
			Read:     read,
			Resolver: engine.Resolver,
		}
		s.diag.ViewTypes = s.viewTypes
	}

	s.translations = frameworklaravel.NewTranslationResolver(ws.RootPath)
	s.symfonyTranslations = frameworksymfony.NewTranslationResolver(ws.RootPath)
	arrays := models.NewFrameworkArrayResolver(ws.Index, ws.RootPath, ws.Framework)

	s.completion = completion.NewProvider(ws.Index, ws.Container, ws.Framework)
	s.completion.SetArrayResolver(arrays)
	if ws.RouteIndex != nil {
		s.completion.SetLaravelRouteIndex(ws.RouteIndex)
	}
	s.completion.SetLaravelAuthorization(ws.Authorization)
	s.completion.SetViewResolver(s.views)
	s.completion.SetTranslationResolver(s.translations)
	s.completion.SetSymfonyTranslationResolver(s.symfonyTranslations)
	s.completion.SetSymfonyCommands(ws.SymfonyCommands)
	if ws.Authorization != nil {
		s.diag.Authorization, s.diag.AuthNames = ws.Authorization, s.completion
	}

	s.hover = hover.NewProvider(ws.Index, ws.Container, ws.Framework)
	s.hover.SetLaravelAuthorization(ws.Authorization)
	s.hover.SetArrayResolver(arrays)

	s.inlayHint = inlayhint.NewProvider(ws.Index, ws.Container)

	s.analyzer = analyzer.NewAnalyzer(ws.Index, ws.Container)
	if ws.RouteIndex != nil {
		s.analyzer.SetLaravelRouteIndex(ws.RouteIndex)
	}
	s.analyzer.SetLaravelAuthorization(ws.Authorization)
	s.analyzer.SetViewResolver(s.views)
	s.analyzer.SetTranslationResolver(s.translations)
	s.analyzer.SetSymfonyTranslationResolver(s.symfonyTranslations)
	s.analyzer.SetSymfonyCommands(ws.SymfonyCommands)
	s.SetConfig(cfg)
	return s
}

// Open loads the project at root (its .tusk-php.json, framework and PHP
// profile), indexes it completely, and wires the analysis over it. Use it
// for one-shot runs; a long-lived server indexes in the background and
// calls New.
func Open(ctx context.Context, root string, opts Options) (*Session, error) {
	project, err := workspace.LoadProject(root, nil)
	if err != nil {
		return nil, err
	}
	ws, err := workspace.Build(ctx, workspace.Options{
		RootPath:       root,
		Framework:      project.Framework,
		Config:         project.Config,
		Logger:         opts.logger(),
		BuiltinProfile: project.Profile,
	})
	if err != nil {
		return nil, err
	}
	return New(ws, opts), nil
}

// Config is the project's current configuration.
func (s *Session) Config() *config.Config { return s.ws.Config() }

// SetConfig hands a configuration to every provider that reads settings:
// diagnostics, completion's auto-import alias style and hover. New calls it
// once; a transport calls it again whenever the settings change. The
// workspace takes a new configuration separately, in Refresh.
func (s *Session) SetConfig(cfg *config.Config) {
	s.diag.SetConfig(cfg)
	s.completion.SetAutoImportAliasStyle(cfg.AutoImport.AliasStyle)
	s.hover.SetConfig(cfg)
}

// ReanalyzeSaved works out the on-save rules' findings again, under the
// current settings, for every saved file it holds findings for; a newer
// save meanwhile keeps its own.
func (s *Session) ReanalyzeSaved() {
	s.diag.ReanalyzeSaved()
}

// Analyze returns a file's diagnostics while it is being edited: the fast
// rules, plus the latest on-save and external-tool results for it.
func (s *Session) Analyze(uri, source string) []diagnostics.Diagnostic {
	return s.diag.Analyze(uri, source)
}

// AnalyzeAll returns every diagnostic for a file as it is on disk, on-save
// rules included, computed now: for one-shot runs such as `tusk-php check`
// and the MCP diagnostics tool.
func (s *Session) AnalyzeAll(uri, source string) []diagnostics.Diagnostic {
	return s.diag.AnalyzeAll(uri, source)
}

// Saved runs the on-save rules over a saved file and keeps their findings
// for Analyze to report.
func (s *Session) Saved(uri, source string) {
	s.diag.AnalyzeOnSave(uri, source)
}

// RunTools runs the configured external tools (PHPStan, Pint) over a saved
// file and keeps their findings for Analyze to report. A newer run for the
// file, Closed, StopTools or new tool settings stop it, and its findings are
// dropped. It reports false only when a newer run for the file took over.
func (s *Session) RunTools(uri, filePath string) bool {
	return s.diag.RunTools(uri, filePath)
}

// StopTools stops every external tool run in progress.
func (s *Session) StopTools() {
	s.diag.StopTools()
}

// Closed forgets what was kept for a file.
func (s *Session) Closed(uri string) {
	s.diag.ClearCache(uri)
}

// NativeFindings returns what every native rule finds in a PHP file's
// source, with nothing filtered or suppressed: the raw findings introspection
// shows.
func (s *Session) NativeFindings(uri, source string) []checks.Finding {
	return s.diag.NativeFindings(uri, source)
}

// SourceFiles lists the project's own files that are checked: its indexed
// PHP files and Blade views, as paths, vendor/ included.
func (s *Session) SourceFiles() []string {
	var paths []string
	for _, uri := range s.ws.Index.GetAllFileURIs() {
		if path, err := symbols.URIToPath(uri); err == nil && workspace.IsPHPSource(path) {
			paths = append(paths, path)
		}
	}
	// Blade views declare no symbols, but they are checked like the rest.
	for _, uri := range s.ws.Index.TemplateFileURIs() {
		if path, err := symbols.URIToPath(uri); err == nil && workspace.IsBlade(path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// Completion answers completion requests. A transport sets only its
// client's own preferences on it, such as lazy resolution.
func (s *Session) Completion() *completion.Provider { return s.completion }

// Hover answers hover requests. A transport adds only what it owns, such as
// a coverage store it keeps current.
func (s *Session) Hover() *hover.Provider { return s.hover }

// InlayHints answers inlay hint requests.
func (s *Session) InlayHints() *inlayhint.Provider { return s.inlayHint }

// Analyzer answers definition, references, symbols, rename and signature
// help. A transport adds only what it owns, such as the commands its client
// can run.
func (s *Session) Analyzer() *analyzer.Analyzer { return s.analyzer }

// Views resolves Laravel view names, with the project's registered
// namespaces.
func (s *Session) Views() *frameworklaravel.Views { return s.views }

// BladeProviders are what the project's service providers register with
// Blade.
func (s *Session) BladeProviders() *frameworklaravel.Providers { return s.providers }

// Components are the project's Blade components; invalidate them when a
// component class or view changes.
func (s *Session) Components() *frameworklaravel.Components { return s.components }

// Blade serves completion, hover and definition inside Blade views.
func (s *Session) Blade() *blade.Features { return s.blade }

// ViewTypes types the variables Blade views receive; nil outside a Laravel
// app.
func (s *Session) ViewTypes() *frameworklaravel.ViewTypes { return s.viewTypes }
