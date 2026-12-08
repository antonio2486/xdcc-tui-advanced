package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"xdcc-cli/logx"
	"xdcc-cli/xdcc"
)

// XdccRocksProvider queries the JSON API used by the xdcc.rocks web app:
//
//	GET https://xdcc.rocks/search/?searchword=<word>&getpages=true&page=1
//
// Results are grouped by server > channel > bot > files and split into pages
// (1-based). "maxpages" is only returned when getpages=true.
type XdccRocksProvider struct{}

const (
	xdccRocksURL      = "https://xdcc.rocks/search/"
	xdccRocksMaxPages = 20 // stop after this many pages and report truncation
)

type rocksResponse struct {
	ResponseCode int    `json:"responsecode"`
	State        string `json:"state"`
	Page         int    `json:"page"`
	MaxPages     int    `json:"maxpages"`
	Results      []struct {
		ServerName string `json:"servername"`
		ServerHost string `json:"serverhost"`
		ServerPort int    `json:"serverport"`
		Channels   []struct {
			ChannelName string `json:"channelname"`
			Bots        []struct {
				BotName string `json:"botname"`
				Files   []struct {
					PackNumber int  `json:"packnumber"`
					Outdated   bool `json:"outdated"`
					File       struct {
						FileName        string  `json:"filename"`
						FileSizeInBytes float64 `json:"filesizeinbytes"`
					} `json:"file"`
				} `json:"files"`
			} `json:"bots"`
		} `json:"channels"`
	} `json:"results"`
}

func (p *XdccRocksProvider) fetchPage(word string, page int) (*rocksResponse, error) {
	q := url.Values{}
	q.Set("searchword", word)
	q.Set("page", strconv.Itoa(page))
	if page == 1 {
		q.Set("getpages", "true")
	}
	req, err := http.NewRequest("GET", xdccRocksURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, errTooManyRequests
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status code error: %d %s", res.StatusCode, res.Status)
	}
	r := &rocksResponse{}
	if err := json.NewDecoder(res.Body).Decode(r); err != nil {
		return nil, fmt.Errorf("unexpected response: %v", err)
	}
	return r, nil
}

// errTooManyRequests is returned on HTTP 429.
var errTooManyRequests = errors.New("429 Too Many Requests")

// fetchPageRetry retries a page after 1s, 2s and 4s when rate limited.
func (p *XdccRocksProvider) fetchPageRetry(word string, page int) (*rocksResponse, error) {
	delay := time.Second
	for attempt := 0; ; attempt++ {
		r, err := p.fetchPage(word, page)
		if !errors.Is(err, errTooManyRequests) || attempt == 3 {
			return r, err
		}
		time.Sleep(delay)
		delay *= 2
	}
}

func (r *rocksResponse) files() []XdccFileInfo {
	var out []XdccFileInfo
	for _, srv := range r.Results {
		network := srv.ServerHost
		// Keep non-standard ports; with 6667 the client also tries SSL on 6697.
		if srv.ServerPort != 0 && srv.ServerPort != 6667 {
			network = net.JoinHostPort(srv.ServerHost, strconv.Itoa(srv.ServerPort))
		}
		for _, ch := range srv.Channels {
			channel := ch.ChannelName
			if !strings.HasPrefix(channel, "#") {
				channel = "#" + channel
			}
			for _, bot := range ch.Bots {
				for _, f := range bot.Files {
					out = append(out, XdccFileInfo{
						URL: xdcc.IRCFile{
							Network:  network,
							Channel:  channel,
							UserName: bot.BotName,
							Slot:     f.PackNumber,
						},
						Name: f.File.FileName,
						Size: int64(f.File.FileSizeInBytes),
						Slot: f.PackNumber,
					})
				}
			}
		}
	}
	return out
}

// Search returns every page of results for the first keyword (the
// aggregator always sends a single one), up to xdccRocksMaxPages pages.
func (p *XdccRocksProvider) Search(keywords []string) ([]XdccFileInfo, bool, error) {
	word := strings.Join(keywords, " ")

	first, err := p.fetchPageRetry(word, 1)
	if err != nil {
		return nil, false, err
	}
	if first.ResponseCode != 200 {
		// e.g. 104 "Search was empty or null": no results
		return nil, false, nil
	}

	results := first.files()
	pages := first.MaxPages
	truncated := false
	if pages > xdccRocksMaxPages {
		pages, truncated = xdccRocksMaxPages, true
	}

	// Pages are fetched one at a time: xdcc.rocks answers parallel requests
	// with 429 Too Many Requests.
	for page := 2; page <= pages; page++ {
		r, err := p.fetchPageRetry(word, page)
		if err != nil {
			logx.Printf("search", "xdcc.rocks: page %d of %d failed, stopping: %v", page, pages, err)
			truncated = true
			break
		}
		results = append(results, r.files()...)
	}
	return results, truncated, nil
}
