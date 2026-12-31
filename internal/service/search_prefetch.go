package service

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/search"
	"github.com/xincen0725/token-freedom/internal/core/searchprefetch"
	"github.com/xincen0725/token-freedom/internal/providers/tavily"
)

// PrefetchSearchFunc is the search backend signature for prefetch.
type PrefetchSearchFunc = searchprefetch.SearchFunc

// applyPrefetchSearch ports legacy routes._maybe_prefetch_search: when
// search_prefetch_enabled is on, the last user message is classified by
// wording; a qualifying turn runs one search and appends the rendered hits as
// a trailing user message (after the last message, never into the system
// prompt, so the stable prefix cache survives). A failed or empty search
// leaves the request untouched.
func (r *Registry) applyPrefetchSearch(request contracts.CanonicalRequest) contracts.CanonicalRequest {
	if r == nil || r.Settings == nil || !r.Settings.PrefetchEnabled() {
		return request
	}
	text := searchprefetch.LastUserText(request.Messages)
	if text == "" {
		return request
	}
	searchFn := r.PrefetchSearch
	if searchFn == nil {
		searchFn = func(query string, maxResults int) (search.Response, error) {
			return tavily.Search(query, tavily.Options{MaxResults: maxResults})
		}
	}
	result := searchprefetch.Prefetch(text, searchFn, searchprefetch.MaxHits)
	if result == nil || result.Text == "" {
		return request
	}
	content := result.Text
	messages := make([]contracts.Message, len(request.Messages), len(request.Messages)+1)
	copy(messages, request.Messages)
	messages = append(messages, contracts.Message{Role: contracts.RoleUser, Content: &content})
	request.Messages = messages
	return request
}
