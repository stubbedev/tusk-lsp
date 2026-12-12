package completion

import (
	frameworklaravel "github.com/Tusk-PHP/lsp/internal/framework/laravel"
	"github.com/Tusk-PHP/lsp/internal/protocol"
)

// completeEnvKeys offers the env keys starting with what is typed before the
// cursor at pos, each replacing that text, with the files that set it and
// never its value.
func (p *Provider) completeEnvKeys(env frameworklaravel.EnvKeyContext, pos protocol.Position) []protocol.CompletionItem {
	matches := p.envKeys.Matching(env.Partial)
	typed := protocol.Range{Start: protocol.Position{Line: pos.Line, Character: pos.Character - len(env.Partial)}, End: pos}
	items := make([]protocol.CompletionItem, 0, len(matches))
	for _, key := range matches {
		items = append(items, protocol.CompletionItem{
			Label:    key.Name,
			Kind:     protocol.CompletionItemKindConstant,
			Detail:   key.DefinedIn,
			SortText: "0" + key.Name,
			TextEdit: &protocol.TextEdit{Range: typed, NewText: key.Name},
		})
	}
	return items
}
