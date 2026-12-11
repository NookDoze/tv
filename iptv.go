package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type iptvEntry struct {
	Name      string
	Logo      string
	Group     string
	URL       string
	LatencyMs int64
	Is4K      bool
}

var (
	iptvMu          sync.RWMutex
	iptvFullEntries []iptvEntry
	iptvIPv6Entries []iptvEntry
	iptvLastUpdate  time.Time
	iptvRefreshing  bool

	reIPv6Host  = regexp.MustCompile(`^https?://\[`)
	reTvgLogo   = regexp.MustCompile(`tvg-logo="([^"]*)"`)
	reGroupName = regexp.MustCompile(`group-title="([^"]*)"`)
	reTvgName   = regexp.MustCompile(`tvg-name="([^"]*)"`)

	iptvCheckClient = &http.Client{
		Timeout: 3500 * time.Millisecond,
		Transport: &http.Transport{
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	defaultIPTVSources = []string{
		"https://gh-proxy.org/raw.githubusercontent.com/suxuang/myIPTV/main/ipv4.m3u",
		"https://gh-proxy.org/raw.githubusercontent.com/Guovin/iptv-api/gd/output/result.m3u",
	}
	defaultIPTVIPv6Sources = []string{
		"https://gh-proxy.org/raw.githubusercontent.com/fanmingming/live/main/tv/m3u/ipv6.m3u",
	}
)

func startIPTVScheduler() {
	go func() {
		refreshIPTV()
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			refreshIPTV()
		}
	}()
}

func getIPTVSources() []string {
	if custom := strings.TrimSpace(envOr("IPTV_SOURCES", "")); custom != "" {
		var out []string
		for _, s := range strings.Split(custom, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return defaultIPTVSources
}

func normalizeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.String()
}

func parseM3U(body string) []iptvEntry {
	var out []iptvEntry
	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)

	var curName, curLogo, curGroup string
	hasMeta := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXTINF") {
			hasMeta = true
			curLogo = ""
			curGroup = ""
			if m := reTvgLogo.FindStringSubmatch(line); len(m) > 1 {
				curLogo = m[1]
			}
			if m := reGroupName.FindStringSubmatch(line); len(m) > 1 {
				curGroup = m[1]
			}
			if idx := strings.LastIndex(line, ","); idx >= 0 && idx+1 < len(line) {
				curName = strings.TrimSpace(line[idx+1:])
			} else if m := reTvgName.FindStringSubmatch(line); len(m) > 1 {
				curName = m[1]
			}
		} else if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") {
			if hasMeta && curName != "" {
				u := normalizeURL(line)
				upName := strings.ToUpper(curName)
				upGroup := strings.ToUpper(curGroup)
				is4k := strings.Contains(upName, "4K") || strings.Contains(upName, "8K") || strings.Contains(upGroup, "4K")
				out = append(out, iptvEntry{
					Name:  curName,
					Logo:  curLogo,
					Group: classifyIPTVGroup(curName, curGroup, is4k),
					URL:   u,
					Is4K:  is4k,
				})
			}
			hasMeta = false
		}
	}
	return out
}

func classifyIPTVGroup(name, origGroup string, is4k bool) string {
	if is4k {
		return "4K超清"
	}
	up := strings.ToUpper(name)
	if strings.Contains(up, "CCTV") || strings.Contains(name, "央视") || strings.Contains(name, "CGTN") {
		return "央视频道"
	}
	if strings.Contains(name, "卫视") {
		return "卫视频道"
	}
	if origGroup != "" {
		return sanitizeM3U(origGroup)
	}
	return "其他频道"
}

func isCoreChannel(e iptvEntry) bool {
	return e.Group == "4K超清" || e.Group == "央视频道" || e.Group == "卫视频道"
}

func checkStreamAlive(rawURL string) (bool, int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return false, 0
	}
	req.Header.Set("User-Agent", uaWeb)

	start := time.Now()
	resp, err := iptvCheckClient.Do(req)
	if err != nil {
		return false, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, 0
	}

	buf := make([]byte, 2048)
	n, _ := io.ReadAtLeast(resp.Body, buf, 16)
	if n < 16 {
		return false, 0
	}
	sample := bytes.TrimSpace(buf[:n])
	low := strings.ToLower(string(sample[:minInt(len(sample), 128)]))
	if strings.HasPrefix(low, "<!doctype") || strings.HasPrefix(low, "<html") || strings.HasPrefix(low, "{") {
		return false, 0
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isPlaylist := bytes.HasPrefix(sample, []byte("#EXTM3U"))
	isVideo := strings.Contains(ct, "video") || strings.Contains(ct, "mpegurl") || strings.Contains(ct, "octet-stream") || strings.Contains(ct, "mp2t") || sample[0] == 0x47 || bytes.HasPrefix(sample, []byte("FLV"))
	if !isPlaylist && !isVideo {
		return false, 0
	}
	return true, time.Since(start).Milliseconds()
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func refreshIPTV() {
	iptvMu.Lock()
	if iptvRefreshing {
		iptvMu.Unlock()
		return
	}
	iptvRefreshing = true
	iptvMu.Unlock()
	defer func() {
		iptvMu.Lock()
		iptvRefreshing = false
		iptvMu.Unlock()
	}()

	start := time.Now()
	seenURL := map[string]bool{}
	var candidates []iptvEntry
	var ipv6List []iptvEntry

	for _, src := range getIPTVSources() {
		req, _ := http.NewRequest(http.MethodGet, src, nil)
		req.Header.Set("User-Agent", uaWeb)
		resp, err := httpClient.Do(req)
		if err != nil {
			log.Printf("[iptv] fetch %s failed: %v", src, err)
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			continue
		}
		for _, e := range parseM3U(string(b)) {
			if seenURL[e.URL] {
				continue
			}
			seenURL[e.URL] = true
			if reIPv6Host.MatchString(e.URL) {
				ipv6List = append(ipv6List, e)
				continue
			}
			// Prioritize 4K, CCTV, Satellite TV for health-checking; keep total bounded for fast refresh
			if isCoreChannel(e) {
				candidates = append(candidates, e)
			}
		}
	}

	// Also fetch dedicated IPv6 sources (not health-checked on IPv4-only server)
	for _, src := range defaultIPTVIPv6Sources {
		req, _ := http.NewRequest(http.MethodGet, src, nil)
		req.Header.Set("User-Agent", uaWeb)
		resp, err := httpClient.Do(req)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		resp.Body.Close()
		if err == nil && resp.StatusCode == 200 {
			for _, e := range parseM3U(string(b)) {
				if !seenURL[e.URL] {
					seenURL[e.URL] = true
					ipv6List = append(ipv6List, e)
				}
			}
		}
	}

	log.Printf("[iptv] probing %d IPv4 core candidates (4K/CCTV/Satellite)...", len(candidates))

	const workers = 40
	jobs := make(chan iptvEntry, len(candidates))
	results := make(chan iptvEntry, len(candidates))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range jobs {
				if ok, ms := checkStreamAlive(e.URL); ok {
					e.LatencyMs = ms
					results <- e
				}
			}
		}()
	}
	for _, c := range candidates {
		jobs <- c
	}
	close(jobs)
	wg.Wait()
	close(results)

	byChannel := map[string][]iptvEntry{}
	for e := range results {
		key := e.Group + "|" + e.Name
		byChannel[key] = append(byChannel[key], e)
	}

	var curated []iptvEntry
	for _, list := range byChannel {
		sort.Slice(list, func(i, j int) bool {
			return list[i].LatencyMs < list[j].LatencyMs
		})
		limit := 3
		if len(list) < limit {
			limit = len(list)
		}
		curated = append(curated, list[:limit]...)
	}

	groupOrder := map[string]int{
		"4K超清": 0,
		"央视频道": 1,
		"卫视频道": 2,
	}
	sort.Slice(curated, func(i, j int) bool {
		gi, oki := groupOrder[curated[i].Group]
		if !oki {
			gi = 99
		}
		gj, okj := groupOrder[curated[j].Group]
		if !okj {
			gj = 99
		}
		if gi != gj {
			return gi < gj
		}
		if curated[i].Name != curated[j].Name {
			return curated[i].Name < curated[j].Name
		}
		return curated[i].LatencyMs < curated[j].LatencyMs
	})

	iptvMu.Lock()
	iptvFullEntries = curated
	iptvIPv6Entries = ipv6List
	iptvLastUpdate = time.Now()
	iptvMu.Unlock()

	k4Count := 0
	for _, e := range curated {
		if e.Is4K {
			k4Count++
		}
	}
	log.Printf("[iptv] refresh done in %s: alive=%d (4K=%d), ipv6=%d", time.Since(start).Round(time.Millisecond), len(curated), k4Count, len(ipv6List))
}

func renderIPTVM3U(entries []iptvEntry) string {
	var sb strings.Builder
	sb.WriteString("#EXTM3U x-tvg-url=\"https://epg.112114.xyz/pp.xml\"\n")
	for _, e := range entries {
		name := sanitizeM3U(e.Name)
		group := sanitizeM3U(e.Group)
		logo := sanitizeM3U(e.Logo)
		sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n", name, logo, group, name))
		sb.WriteString(e.URL + "\n")
	}
	return sb.String()
}

func handleTVM3U(w http.ResponseWriter, r *http.Request) {
	iptvMu.RLock()
	entries := iptvFullEntries
	iptvMu.RUnlock()
	if len(entries) == 0 {
		http.Error(w, "IPTV list is warming up, please retry in 15 seconds", http.StatusServiceUnavailable)
		return
	}
	writeM3U(w, r, renderIPTVM3U(entries))
}

func handleTVIPv6M3U(w http.ResponseWriter, r *http.Request) {
	iptvMu.RLock()
	entries := iptvIPv6Entries
	iptvMu.RUnlock()
	if len(entries) == 0 {
		http.Error(w, "IPTV IPv6 list is warming up, please retry in 15 seconds", http.StatusServiceUnavailable)
		return
	}
	writeM3U(w, r, renderIPTVM3U(entries))
}
