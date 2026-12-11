package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type douyuEncData struct {
	Key       string `json:"key"`
	RandStr   string `json:"rand_str"`
	EncTime   int    `json:"enc_time"`
	ExpireAt  int64  `json:"expire_at"`
	IsSpecial int    `json:"is_special"`
	EncData   string `json:"enc_data"`
}

type douyuListItem struct {
	RID int    `json:"rid"`
	NN  string `json:"nn"`
	RN  string `json:"rn"`
	AV  string `json:"av"`
}

var (
	douyuMu          sync.RWMutex
	douyuEncCache    *douyuEncData
	douyuEncDID      string
	douyuEncExpire   time.Time
	douyuM3UCache    []douyuListItem
	douyuM3UTime     time.Time
	douyuCookieFile  = envOr("DOUYU_COOKIE_FILE", "/app/douyu_cookie.txt")
	douyuDefaultRate = envOr("DOUYU_DEFAULT_RATE", "0")
	reDyDID          = regexp.MustCompile(`dy_did=([^;\s]+)`)
)

func loadDouyuCookie() (string, string) {
	if b, err := os.ReadFile(douyuCookieFile); err == nil {
		c := strings.TrimSpace(string(b))
		if c != "" {
			did := "10000000000000000000000000001501"
			if m := reDyDID.FindStringSubmatch(c); len(m) > 1 {
				did = m[1]
			}
			return c, did
		}
	}
	did := "10000000000000000000000000001501"
	return "dy_did=" + did, did
}

func getDouyuEncryption(cookie, did string) (*douyuEncData, error) {
	douyuMu.RLock()
	if douyuEncCache != nil && douyuEncDID == did && time.Now().Before(douyuEncExpire) {
		d := douyuEncCache
		douyuMu.RUnlock()
		return d, nil
	}
	douyuMu.RUnlock()

	apiURL := "https://www.douyu.com/wgapi/livenc/liveweb/websec/getEncryption?did=" + url.QueryEscape(did)
	req, _ := http.NewRequest(http.MethodGet, apiURL, nil)
	req.Header.Set("User-Agent", uaWeb)
	req.Header.Set("Cookie", cookie)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var out struct {
		Error int          `json:"error"`
		Data  douyuEncData `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != 0 {
		return nil, fmt.Errorf("getEncryption error=%d", out.Error)
	}

	exp := time.Now().Add(5 * time.Minute)
	if out.Data.ExpireAt > time.Now().Unix()+120 {
		exp = time.Unix(out.Data.ExpireAt-60, 0)
	}

	douyuMu.Lock()
	douyuEncCache = &out.Data
	douyuEncDID = did
	douyuEncExpire = exp
	douyuMu.Unlock()
	return &out.Data, nil
}

func fetchDouyuPlay(roomID, rate, cdn string) (string, map[string]any, error) {
	cookie, did := loadDouyuCookie()
	enc, err := getDouyuEncryption(cookie, did)
	if err != nil {
		return "", nil, err
	}

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	u := enc.RandStr
	for i := 0; i < enc.EncTime; i++ {
		u = md5Hex(u + enc.Key)
	}
	salt := roomID + ts
	if enc.IsSpecial != 0 {
		salt = ""
	}
	auth := md5Hex(u + enc.Key + salt)

	form := url.Values{}
	form.Set("enc_data", enc.EncData)
	form.Set("tt", ts)
	form.Set("did", did)
	form.Set("auth", auth)
	form.Set("cdn", cdn)
	form.Set("rate", rate)
	form.Set("hevc", "0")
	form.Set("fa", "0")
	form.Set("ive", "0")
	form.Set("ver", "219032101")

	apiURL := "https://www.douyu.com/lapi/live/getH5PlayV1/" + url.PathEscape(roomID)
	req, _ := http.NewRequest(http.MethodPost, apiURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", uaWeb)
	req.Header.Set("Referer", "https://www.douyu.com/"+roomID)
	req.Header.Set("Origin", "https://www.douyu.com")
	req.Header.Set("Cookie", cookie)

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	var out struct {
		Error int            `json:"error"`
		Msg   string         `json:"msg"`
		Data  map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", nil, err
	}
	if out.Error != 0 {
		return "", map[string]any{"error": out.Error, "msg": out.Msg}, nil
	}

	rtmpURL, _ := out.Data["rtmp_url"].(string)
	rtmpLive, _ := out.Data["rtmp_live"].(string)
	if rtmpURL == "" || rtmpLive == "" {
		return "", out.Data, nil
	}
	if strings.Contains(rtmpLive, "_550.") {
		log.Printf("[WARN] Douyu room %s returned _550 stream; check if douyu_cookie.txt expired", roomID)
	}
	return rtmpURL + "/" + rtmpLive, out.Data, nil
}

func handleDouyuRoom(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimPrefix(r.URL.Path, "/douyu/")
	roomID = strings.Trim(roomID, "/")
	if roomID == "" || strings.Contains(roomID, "/") {
		http.NotFound(w, r)
		return
	}

	qs := r.URL.Query()
	rate := qs.Get("rate")
	if rate == "" {
		rate = douyuDefaultRate
	}
	cdn := qs.Get("cdn")

	streamURL, meta, err := fetchDouyuPlay(roomID, rate, cdn)
	if err != nil {
		http.Error(w, "douyu api error: "+err.Error(), http.StatusBadGateway)
		return
	}
	if streamURL == "" {
		http.Error(w, "douyu room offline or not found", http.StatusNotFound)
		return
	}

	if strings.EqualFold(qs.Get("type"), "json") {
		writeJSON(w, r, map[string]any{
			"url":        streamURL,
			"rate":       meta["rate"],
			"cdn":        meta["rtmp_cdn"],
			"multirates": meta["multirates"],
		})
		return
	}

	if r.Method != http.MethodHead && (qs.Get("proxy") == "1" || strings.EqualFold(qs.Get("proxy"), "true")) {
		streamProxy(w, r, streamURL, uaWeb, "https://www.douyu.com/"+roomID)
		return
	}

	writeRedirect(w, streamURL)
}

func fetchDouyuYQKList() []douyuListItem {
	douyuMu.RLock()
	if len(douyuM3UCache) > 0 && time.Since(douyuM3UTime) < 3*time.Minute {
		items := douyuM3UCache
		douyuMu.RUnlock()
		return items
	}
	douyuMu.RUnlock()

	const maxPages = 6
	results := make([][]douyuListItem, maxPages)
	var wg sync.WaitGroup
	for p := 1; p <= maxPages; p++ {
		wg.Add(1)
		go func(page int) {
			defer wg.Done()
			apiURL := fmt.Sprintf("https://www.douyu.com/gapi/rkc/directory/mixList/2_208/%d", page)
			req, _ := http.NewRequest(http.MethodGet, apiURL, nil)
			req.Header.Set("User-Agent", uaWeb)
			resp, err := httpClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var out struct {
				Data struct {
					RL []douyuListItem `json:"rl"`
				} `json:"data"`
			}
			if json.NewDecoder(resp.Body).Decode(&out) == nil {
				results[page-1] = out.Data.RL
			}
		}(p)
	}
	wg.Wait()

	seen := map[int]bool{}
	var merged []douyuListItem
	for _, pageItems := range results {
		for _, item := range pageItems {
			if item.RID == 0 || seen[item.RID] {
				continue
			}
			seen[item.RID] = true
			merged = append(merged, item)
		}
	}

	if len(merged) > 0 {
		douyuMu.Lock()
		douyuM3UCache = merged
		douyuM3UTime = time.Now()
		douyuMu.Unlock()
	}
	return merged
}

func handleDouyuM3U(w http.ResponseWriter, r *http.Request) {
	items := fetchDouyuYQKList()
	base := baseURLFromReq(r)
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	for _, it := range items {
		title := sanitizeM3U(it.RN)
		if title == "" {
			title = sanitizeM3U(it.NN)
		}
		logo := ""
		if it.AV != "" {
			logo = fmt.Sprintf("https://apic.douyucdn.cn/upload/%s_big.jpg", it.AV)
		}
		sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-logo=\"%s\" group-title=\"斗鱼一起看\",%s\n", logo, title))
		sb.WriteString(fmt.Sprintf("%s/douyu/%d\n", base, it.RID))
	}
	writeM3U(w, r, sb.String())
}
