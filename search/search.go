package search

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"xdcc-cli/logx"
	"xdcc-cli/xdcc"
)

// httpClient keeps a search from hanging when a provider does not respond.
var httpClient = &http.Client{Timeout: 30 * time.Second}

func providerName(p XdccSearchProvider) string {
	switch p.(type) {
	case *XdccEuProvider:
		return "xdcc.eu"
	case *XdccRocksProvider:
		return "xdcc.rocks"
	}
	return fmt.Sprintf("%T", p)
}

type XdccFileInfo struct {
	URL      xdcc.IRCFile
	Name     string
	Size     int64
	Slot     int
	Provider string // search engine that listed it
}

// XdccSearchProvider is a search engine. truncated is true when the engine
// stopped before returning every match (result or page limit).
type XdccSearchProvider interface {
	Search(keywords []string) (results []XdccFileInfo, truncated bool, err error)
}

type ProviderAggregator struct {
	providerList []XdccSearchProvider
}

const MaxProviders = 100

func NewProviderAggregator(providers ...XdccSearchProvider) *ProviderAggregator {
	return &ProviderAggregator{
		providerList: providers,
	}
}

func (registry *ProviderAggregator) AddProvider(provider XdccSearchProvider) {
	registry.providerList = append(registry.providerList, provider)
}

const MaxResults = 1024

// Result is the outcome of a search across all providers.
type Result struct {
	Items     []XdccFileInfo
	SentQuery string // keyword actually sent to the providers
	Truncated bool   // a provider hit its result limit: matches may be missing
}

// MatchesAll reports whether name contains every keyword, in any order,
// ignoring case.
func MatchesAll(name string, keywords []string) bool {
	name = strings.ToLower(name)
	for _, k := range keywords {
		if !strings.Contains(name, strings.ToLower(k)) {
			return false
		}
	}
	return true
}

// longestKeyword returns the most specific keyword (the longest one).
func longestKeyword(keywords []string) string {
	best := ""
	for _, k := range keywords {
		if len(k) > len(best) {
			best = k
		}
	}
	return best
}

// packKey identifies a pack regardless of letter case, so that the same pack
// listed by two providers is shown only once.
func packKey(f xdcc.IRCFile) xdcc.IRCFile {
	return xdcc.IRCFile{
		Network:  strings.ToLower(f.Network),
		Channel:  strings.ToLower(f.Channel),
		UserName: strings.ToLower(f.UserName),
		Slot:     f.Slot,
	}
}

// Search sends a single keyword (the longest one) to every provider, then
// keeps only the results whose name contains all keywords, in any order.
// Providers such as xdcc.eu require keywords in the same order as in the file
// name, so sending them all would miss results.
func (registry *ProviderAggregator) Search(keywords []string) (*Result, error) {
	sent := longestKeyword(keywords)
	allResults := make(map[xdcc.IRCFile]XdccFileInfo)
	result := &Result{SentQuery: sent}

	mtx := sync.Mutex{}

	wg := sync.WaitGroup{}
	wg.Add(len(registry.providerList))
	for _, p := range registry.providerList {
		go func(p XdccSearchProvider) {
			defer wg.Done()
			resList, truncated, err := p.Search([]string{sent})
			if err != nil {
				logx.Printf("search", "provider %s failed: %v", providerName(p), err)
				return
			}

			matched := 0
			mtx.Lock()
			for _, res := range resList {
				if MatchesAll(res.Name, keywords) {
					res.Provider = providerName(p)
					// the same pack may come from several providers
					allResults[packKey(res.URL)] = res
					matched++
				}
			}
			if truncated {
				result.Truncated = true
			}
			mtx.Unlock()

			if len(keywords) > 1 {
				logx.Printf("search", "%s: %d results for %q, %d contain all keywords", providerName(p), len(resList), sent, matched)
			} else {
				logx.Printf("search", "%s: %d results", providerName(p), len(resList))
			}
			if truncated {
				logx.Printf("search", "WARNING: %s did not return every result, some matches may be missing: use a more specific keyword", providerName(p))
			}
		}(p)
	}
	wg.Wait()

	for _, res := range allResults {
		result.Items = append(result.Items, res)
	}
	return result, nil
}

const (
	KiloByte = 1024
	MegaByte = KiloByte * 1024
	GigaByte = MegaByte * 1024
)

func parseFileSize(sizeStr string) (int64, error) {
	if len(sizeStr) == 0 {
		return -1, errors.New("empty string")
	}
	lastChar := sizeStr[len(sizeStr)-1]
	sizePart := sizeStr[:len(sizeStr)-1]

	size, err := strconv.ParseFloat(sizePart, 32)

	if err != nil {
		return -1, err
	}
	switch lastChar {
	case 'G':
		return int64(size * GigaByte), nil
	case 'M':
		return int64(size * MegaByte), nil
	case 'K':
		return int64(size * KiloByte), nil
	}
	return -1, errors.New("unable to parse: " + sizeStr)
}
