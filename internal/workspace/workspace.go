package workspace

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Tusk-PHP/lsp/internal/composer"
	"github.com/Tusk-PHP/lsp/internal/config"
	"github.com/Tusk-PHP/lsp/internal/container"
	frameworklaravel "github.com/Tusk-PHP/lsp/internal/framework/laravel"
	frameworkmagento "github.com/Tusk-PHP/lsp/internal/framework/magento"
	frameworksymfony "github.com/Tusk-PHP/lsp/internal/framework/symfony"
	"github.com/Tusk-PHP/lsp/internal/models"
	"github.com/Tusk-PHP/lsp/internal/symbols"
	"github.com/Tusk-PHP/lsp/internal/textpos"
)

type Options struct {
	RootPath       string
	Framework      string
	Config         *config.Config
	Logger         *log.Logger
	BuiltinProfile symbols.BuiltinProfile
}

type Bootstrapped struct {
	RootPath  string
	Framework string
	Logger    *log.Logger

	current atomic.Pointer[settings]

	Index      *symbols.Index
	Container  *container.ContainerAnalyzer
	RouteIndex *frameworklaravel.RouteIndex
	// ViewData indexes the data a Laravel app passes to its views.
	ViewData *frameworklaravel.ViewData
	// ValidationExtensions are the custom validation rules a Laravel app's
	// files and packages register.
	ValidationExtensions *frameworklaravel.ValidationExtensions
	// ValidationHelpers are the project's methods that supply validation
	// rules to a rules position elsewhere.
	ValidationHelpers *frameworklaravel.ValidationHelpers
	// Aliases are the Laravel class aliases (facades by short name), read
	// with the Composer dependencies.
	Aliases       *frameworklaravel.Aliases
	SymfonyRoutes []frameworksymfony.Route
	// SymfonyCommands are the project's console commands; nil unless the
	// framework is Symfony. Filled by ScanSymfonyCommands, then kept current
	// file by file with UpdateFile.
	SymfonyCommands *frameworksymfony.CommandIndex
	SchemaCache     *models.SchemaCache
	Schema          *models.Schema

	profileMu sync.Mutex
	profile   atomic.Pointer[symbols.BuiltinProfile]

	autoloadMu      sync.Mutex
	autoloadRead    bool
	autoloadEntries []composer.AutoloadEntry
	projectFiles    *projectFiles
	vendorFiles     atomic.Pointer[map[string]struct{}]

	// modelMu guards what model analysis read, for re-analysing one file
	// later: Schema once AnalyzeModels has set it, and the following.
	modelMu          sync.RWMutex
	modelsAnalyzed   bool
	migrationColumns map[string]map[string]*models.MigrationColumn
	castDependents   castDependents
}

func New(opts Options) *Bootstrapped {
	cfg := opts.Config
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	index := symbols.NewIndexFor(opts.BuiltinProfile.Grammars)
	index.RegisterBuiltinsForProfile(opts.BuiltinProfile)
	index.SetOptionalNamespaces(composer.SuggestedNamespaces(opts.RootPath))
	index.SetTemplateMappings(frameworklaravel.TemplateMappings())
	if opts.Framework == "magento" {
		index.SetClassGenerator(frameworkmagento.GeneratedClasses{})
	}

	var routeIndex *frameworklaravel.RouteIndex
	var aliases *frameworklaravel.Aliases
	var viewData *frameworklaravel.ViewData
	var validationExtensions *frameworklaravel.ValidationExtensions
	var validationHelpers *frameworklaravel.ValidationHelpers
	var commands *frameworksymfony.CommandIndex
	if opts.Framework == "symfony" {
		commands = frameworksymfony.NewCommandIndex(index.GrammarOf)
	}
	if opts.Framework == "laravel" {
		index.SetCallForwards(frameworklaravel.CallForwards())
		index.SetScopeConventions(frameworklaravel.ScopeConventions())
		index.SetCollectionFactories(frameworklaravel.CollectionFactories())
		routeIndex = frameworklaravel.NewRouteIndex(opts.RootPath, index.GrammarOf)
		viewData = frameworklaravel.NewViewData(opts.RootPath)
		validationExtensions = frameworklaravel.NewValidationExtensions(index.GrammarOf)
		validationHelpers = frameworklaravel.NewValidationHelpers(index.GrammarOf)
		aliases = frameworklaravel.NewAliases(opts.RootPath, index.GrammarOf)
		index.SetClassGenerator(aliases)
	}

	ws := &Bootstrapped{
		RootPath:             opts.RootPath,
		Framework:            opts.Framework,
		Logger:               opts.Logger,
		Index:                index,
		Container:            container.NewContainerAnalyzer(index, opts.RootPath, opts.Framework),
		RouteIndex:           routeIndex,
		ViewData:             viewData,
		ValidationExtensions: validationExtensions,
		ValidationHelpers:    validationHelpers,
		Aliases:              aliases,
		SymfonyCommands:      commands,
		SchemaCache:          models.NewSchemaCache(),
		projectFiles:         newProjectFiles(cfg.MaxIndexFiles),
	}
	ws.current.Store(newSettings(cfg))
	profile := opts.BuiltinProfile
	ws.profile.Store(&profile)
	return ws
}

type settings struct {
	config  *config.Config
	exclude excludeRules
}

func newSettings(cfg *config.Config) *settings {
	return &settings{config: cfg, exclude: newExcludeRules(cfg.ExcludePaths)}
}

func (ws *Bootstrapped) Config() *config.Config {
	return ws.current.Load().config
}

func Build(ctx context.Context, opts Options) (*Bootstrapped, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	ws := New(opts)
	if err := ws.Load(ctx); err != nil {
		return nil, err
	}
	return ws, nil
}

func (ws *Bootstrapped) Load(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ws.IndexWorkspace()
	if err := ctx.Err(); err != nil {
		return err
	}
	ws.IndexComposerDependencies()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ws.Container.Analyze(); err != nil {
		ws.logf("container: %v", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ws.ScanRoutes(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ws.AnalyzeModels()
	ws.ScanSymfonyCommands()
	ws.Index.WarmSearchIndexes()
	ws.Index.MarkReady()
	return nil
}

type IndexedFiles struct {
	Count     int
	Truncated bool
}

func MaxIndexFilesWarning(limit int) string {
	return fmt.Sprintf("Stopped indexing at maxIndexFiles (%d files); classes in the rest of the workspace will be unknown. Set maxIndexFiles to 0 to index everything.", limit)
}

func (ws *Bootstrapped) IndexWorkspace() IndexedFiles {
	if ws == nil {
		return IndexedFiles{}
	}

	ws.logf("Indexing workspace: %s", ws.RootPath)

	current := ws.current.Load()
	ws.projectFiles.begin()
	var ideHelperFiles []string
	complete := walkScope(ws.RootPath, current.exclude, ws.projectFiles.admit, func(path string) {
		// Blade views declare no symbols; only their place is kept, for
		// references and rename, and their PHP is read when it's needed.
		if IsBlade(path) {
			ws.Index.AddTemplateFile(symbols.PathToURI(path))
			if ws.ViewData != nil {
				if content, err := textpos.ReadText(path); err == nil {
					ws.ViewData.IndexFile(symbols.PathToURI(path), content)
				}
			}
			return
		}
		if IsIDEHelperFile(path) {
			ideHelperFiles = append(ideHelperFiles, path)
			return
		}
		if content, err := textpos.ReadText(path); err == nil {
			ws.Index.IndexFileWithSource(symbols.PathToURI(path), content, symbols.SourceProject)
			ws.ViewData.IndexFile(symbols.PathToURI(path), content)
			ws.ValidationExtensions.IndexFile(symbols.PathToURI(path), content)
			ws.ValidationHelpers.IndexFile(symbols.PathToURI(path), content)
		}
	})
	if !complete {
		ws.logf("%s", MaxIndexFilesWarning(current.config.MaxIndexFiles))
	}

	for _, path := range ideHelperFiles {
		if content, err := textpos.ReadText(path); err == nil {
			ws.Index.IndexIDEHelperFile(symbols.PathToURI(path), content)
			ws.logf("Indexed IDE helper: %s", filepath.Base(path))
		}
	}

	count := ws.projectFiles.finish()
	ws.logf("Indexed %d PHP files", count)
	return IndexedFiles{Count: count, Truncated: !complete}
}

func (ws *Bootstrapped) WalkSources(dir string, visit func(path string, info fs.FileInfo) error) {
	walkSources(ws.RootPath, dir, ws.current.Load().exclude, visit)
}

func walkSources(root, dir string, exclude excludeRules, visit func(path string, info fs.FileInfo) error) {
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if exclude.excludesDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !IsPHPSource(path) {
			return nil
		}
		return visit(path, info)
	})
}

func (ws *Bootstrapped) excludedDir(path string) bool {
	return ws.current.Load().exclude.excludesDir(ws.RootPath, path)
}

func (ws *Bootstrapped) IndexComposerDependencies() int {
	if ws == nil {
		return 0
	}
	return ws.indexComposerDependencies(func(string) bool { return false })
}

func (ws *Bootstrapped) indexComposerDependencies(editorOwns func(path string) bool) int {

	if ws.Aliases != nil {
		ws.Aliases.Load()
	}

	vendorFiles := map[string]struct{}{}
	indexVendorFile := func(path string) {
		uri := symbols.PathToURI(path)
		if editorOwns(path) {
			vendorFiles[uri] = struct{}{}
			return
		}
		content, err := textpos.ReadText(path)
		if err != nil {
			return
		}
		ws.Index.IndexFileWithSource(uri, content, symbols.SourceVendor)
		ws.ValidationExtensions.IndexFile(uri, content)
		vendorFiles[uri] = struct{}{}
	}
	for _, entry := range ws.autoload() {
		switch {
		case entry.IsFile && entry.IsVendor:
			indexVendorFile(entry.Path)
		case entry.IsFile && editorOwns(entry.Path):
		case entry.IsFile:
			if content, err := textpos.ReadText(entry.Path); err == nil {
				uri := symbols.PathToURI(entry.Path)
				ws.Index.IndexFileWithSource(uri, content, symbols.SourceProject)
				ws.ValidationExtensions.IndexFile(uri, content)
				ws.ValidationHelpers.IndexFile(uri, content)
			}
		case entry.IsVendor:
			_ = filepath.WalkDir(entry.Path, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(path, ".php") {
					indexVendorFile(path)
				}
				return nil
			})
		}
	}
	removed := ws.Index.RemoveVendorFilesExcept(vendorFiles)
	if previous := ws.vendorFiles.Swap(&vendorFiles); previous != nil {
		for uri := range *previous {
			if _, kept := vendorFiles[uri]; !kept {
				ws.ValidationExtensions.IndexFile(uri, "")
			}
		}
	}

	ws.logf("Indexed %d vendor PHP files from Composer dependencies, removed %d that are no longer installed", len(vendorFiles), removed)
	return len(vendorFiles)
}

// IsVendorFile reports whether uri is one of the files the last
// IndexComposerDependencies indexed from the project's Composer
// dependencies.
func (ws *Bootstrapped) IsVendorFile(uri string) bool {
	files := ws.vendorFiles.Load()
	if files == nil {
		return false
	}
	_, vendor := (*files)[uri]
	return vendor
}

func (ws *Bootstrapped) ScanRoutes() error {
	if ws == nil {
		return nil
	}
	if ws.RouteIndex != nil {
		if err := ws.RouteIndex.ScanWorkspace(); err != nil {
			return err
		}
	}
	if ws.Framework == "symfony" {
		ws.SymfonyRoutes = frameworksymfony.DiscoverRoutes(ws.Index)
	}
	return nil
}

func (ws *Bootstrapped) AnalyzeModels() {
	ws.AnalyzeModelClasses()
	ws.AnalyzeModelSchema()
}

func (ws *Bootstrapped) AnalyzeModelClasses() {
	if ws == nil {
		return
	}
	switch ws.Framework {
	case "laravel":
		ws.castDependents.replaceAll(models.AnalyzeEloquentModels(ws.Index, ws.RootPath))
	case "symfony":
		models.AnalyzeDoctrineEntities(ws.Index, ws.RootPath)
	}
}

func (ws *Bootstrapped) AnalyzeModelSchema() {
	if ws == nil {
		return
	}
	schema, _ := models.ScanSchema(ws.RootPath, ws.Framework, ws.Config(), ws.Logger, ws.SchemaCache)
	models.InjectDatabaseSchema(ws.Index, ws.RootPath, ws.Framework, schema)
	var migrationColumns map[string]map[string]*models.MigrationColumn
	if ws.Framework == "laravel" && (schema == nil || schema.Source != models.SchemaSourceMigrations) {
		migrationColumns = models.ScanMigrationColumns(ws.RootPath)
		models.InjectMigrationColumns(ws.Index, migrationColumns)
	}
	ws.modelMu.Lock()
	ws.Schema = schema
	ws.migrationColumns = migrationColumns
	ws.modelsAnalyzed = true
	ws.modelMu.Unlock()
}

// ScanSymfonyCommands finds the console commands the project declares. It
// reads every indexed project file, so it runs once the workspace is indexed,
// off any request path.
func (ws *Bootstrapped) ScanSymfonyCommands() {
	if ws == nil || ws.SymfonyCommands == nil {
		return
	}
	ws.SymfonyCommands.ReplaceWith(frameworksymfony.DiscoverCommands(ws.Index))
}

// UpdateFile keeps what the workspace derives file by file current after
// uri was re-indexed with source: the models it declares and its console
// commands. Its work grows with the file only.
func (ws *Bootstrapped) UpdateFile(uri, source string) {
	if ws == nil {
		return
	}
	ws.AnalyzeModelFile(uri, source)
	ws.SymfonyCommands.UpdateFile(uri, source)
}

// AnalyzeModelFile re-runs model analysis for the models declared in one file
// after it was re-indexed, which drops the members model analysis added to
// them (relations, accessors, database columns). source is the file's
// current text. It does nothing until AnalyzeModels has run, and its work
// grows with the file only.
func (ws *Bootstrapped) AnalyzeModelFile(uri, source string) {
	if ws == nil {
		return
	}
	ws.modelMu.RLock()
	analyzed, schema, migrationColumns := ws.modelsAnalyzed, ws.Schema, ws.migrationColumns
	ws.modelMu.RUnlock()
	if !analyzed {
		return
	}
	ws.castDependents.set(uri, models.AnalyzeModelFile(ws.Index, ws.RootPath, ws.Framework, uri, source, schema, migrationColumns))
}

// SchemaIsLive reports whether the database columns given to models were
// read from a live database, which lists every column of a table, rather
// than worked out from migrations, which can miss some.
func (ws *Bootstrapped) SchemaIsLive() bool {
	if ws == nil {
		return false
	}
	ws.modelMu.RLock()
	defer ws.modelMu.RUnlock()
	return ws.Schema != nil && ws.Schema.Source == models.SchemaSourceLive
}

func IsIDEHelperFile(path string) bool {
	base := filepath.Base(path)
	return base == "_ide_helper_models.php" || base == "_ide_helper.php"
}

func (ws *Bootstrapped) logf(format string, args ...any) {
	if ws != nil && ws.Logger != nil {
		ws.Logger.Printf(format, args...)
	}
}
