package workspace

import "github.com/Tusk-PHP/lsp/internal/symbols"

// IndexFile indexes uri's new text source and re-analyses what it declares.
// castDependents are the other model files whose attribute cast types were
// read from a class uri declares, before or after the edit: pass them to
// RefreshModels, in the background.
func (ws *Bootstrapped) IndexFile(uri, source string) (castDependents []string) {
	ws.ViewData.IndexFile(uri, source)
	if IsBlade(uri) {
		ws.Index.AddTemplateFile(uri)
		return nil
	}
	tracked := false
	var before []string
	if path, err := symbols.URIToPath(uri); err == nil && IsIDEHelperFile(path) {
		ws.Index.IndexIDEHelperFile(uri, source)
	} else {
		tracked = ws.castDependents.tracking()
		if tracked {
			before = declaredClasses(ws.Index, uri)
		}
		ws.Index.IndexFile(uri, source)
	}
	ws.updateFromTree(uri, source)
	if tracked {
		castDependents = ws.castDependents.of(append(before, declaredClasses(ws.Index, uri)...), uri)
	}
	return castDependents
}

func (ws *Bootstrapped) updateFromTree(uri, source string) {
	if path, err := symbols.URIToPath(uri); err != nil || !IsIDEHelperFile(path) {
		ws.UpdateFile(uri, source)
		ws.ValidationExtensions.IndexFile(uri, source)
		ws.ValidationHelpers.IndexFile(uri, source)
	}
	if ws.RouteIndex != nil {
		ws.RouteIndex.IndexFile(uri, source)
	}
}

// RemoveFile drops uri from the index. castDependents are as for IndexFile.
func (ws *Bootstrapped) RemoveFile(uri string) (castDependents []string) {
	if ws.castDependents.tracking() {
		castDependents = ws.castDependents.of(declaredClasses(ws.Index, uri), uri)
	}
	ws.Index.RemoveFile(uri)
	ws.ValidationExtensions.IndexFile(uri, "")
	ws.forgetProjectFile(uri)
	return castDependents
}

func (ws *Bootstrapped) forgetProjectFile(uri string) {
	ws.castDependents.set(uri, nil)
	ws.ViewData.IndexFile(uri, "")
	ws.ValidationHelpers.IndexFile(uri, "")
	ws.SymfonyCommands.UpdateFile(uri, "")
	if ws.RouteIndex != nil {
		ws.RouteIndex.RemoveFile(uri)
	}
}
