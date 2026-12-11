package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type huyaStreamInfo struct {
	SCdnType     string `json:"sCdnType"`
	SStreamName  string `json:"sStreamName"`
	SFlvUrl      string `json:"sFlvUrl"`
	SFlvAntiCode string `json:"sFlvAntiCode"`
	SHlsUrl      string `json:"sHlsUrl"`
	SHlsAntiCode string `json:"sHlsAntiCode"`
}

type huyaRoomCacheItem struct {
	ts    time.Time
	infos []huyaStreamInfo
}

type huyaListItem struct {
	ProfileRoom  string `json:"profileRoom"`
	Nick         string `json:"nick"`
	Introduction string `json:"introduction"`
	Avatar180    string `json:"avatar180"`
	GameFullName string `json:"gameFullName"`
}

var (
	huyaMu          sync.RWMutex
	huyaUID         string
	huyaUIDTime     time.Time
	huyaRoomCache   = map[string]huyaRoomCacheItem{}
	huyaM3UCache    []huyaListItem
	huyaM3UTime     time.Time
	huyaDefaultCDN  = strings.ToUpper(envOr("HUYA_DEFAULT_CDN", "AL"))
	huyaAutoProxyUA = strings.ToLower(envOr("AUTO_PROXY_BLOCKED_UA", "true")) == "true"

	huyaCDNAlias = map[string]string{
		"al": "AL", "alicdn": "AL",
		"tx": "TX", "txcdn": "TX",
		"hs": "HS", "hscdn": "HS",
		"hw": "HW", "hwcdn": "HW",
		"hy": "HY", "hycdn": "HY",
		"ws": "WS", "wscdn": "WS",
	}
)

func getHuyaAnonymousUID() string {
	huyaMu.RLock()
	if huyaUID != "" && time.Since(huyaUIDTime) < 6*time.Hour {
		uid := huyaUID
		huyaMu.RUnlock()
		return uid
	}
	huyaMu.RUnlock()

	payload := []byte(`{"appId":5002,"byPass":3,"context":"","version":"2.4","data":{}}`)
	req, _ := http.NewRequest(http.MethodPost, "https://udblgn.huya.com/web/anonymousLogin", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", uaMobile)

	resp, err := httpClient.Do(req)
	if err == nil {
		defer resp.Body.Close()
		var out struct {
			Data struct {
				UID json.RawMessage `json:"uid"`
			} `json:"data"`
		}
		if json.NewDecoder(resp.Body).Decode(&out) == nil && len(out.Data.UID) > 0 {
			uid := strings.Trim(string(out.Data.UID), `"`)
			if uid != "" {
				huyaMu.Lock()
				huyaUID = uid
				huyaUIDTime = time.Now()
				huyaMu.Unlock()
				return uid
			}
		}
	}
	return strconv.FormatInt(1400000000000+rand.Int63n(99999999999), 10)
}

func fetchHuyaRoomStreams(roomID string) ([]huyaStreamInfo, bool, error) {
	huyaMu.RLock()
	if item, ok := huyaRoomCache[roomID]; ok && time.Since(item.ts) < 15*time.Second {
		huyaMu.RUnlock()
		return item.infos, true, nil
	}
	huyaMu.RUnlock()

	apiURL := "https://mp.huya.com/cache.php?m=Live&do=profileRoom&roomid=" + url.QueryEscape(roomID)
	req, _ := http.NewRequest(http.MethodGet, apiURL, nil)
	req.Header.Set("User-Agent", uaMobile)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	var out struct {
		Status int `json:"status"`
		Data   struct {
			LiveStatus string `json:"liveStatus"`
			Stream     struct {
				BaseSteamInfoList []huyaStreamInfo `json:"baseSteamInfoList"`
			} `json:"stream"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, false, err
	}
	if out.Status != 200 || out.Data.LiveStatus != "ON" || len(out.Data.Stream.BaseSteamInfoList) == 0 {
		return nil, false, nil
	}

	infos := out.Data.Stream.BaseSteamInfoList
	huyaMu.Lock()
	huyaRoomCache[roomID] = huyaRoomCacheItem{ts: time.Now(), infos: infos}
	huyaMu.Unlock()
	return infos, true, nil
}

func buildHuyaURL(info huyaStreamInfo, media, ratio string) (string, error) {
	anti := info.SFlvAntiCode
	base := info.SFlvUrl
	ext := "flv"
	ctype := "huya_pc_exe"
	tVal := "100"
	if media == "hls" {
		anti = info.SHlsAntiCode
		base = info.SHlsUrl
		ext = "m3u8"
		ctype = "tars_mp"
		tVal = "102"
	}

	q, err := url.ParseQuery(anti)
	if err != nil {
		return "", err
	}
	fmEscaped := q.Get("fm")
	fmUnescaped, _ := url.QueryUnescape(fmEscaped)
	fmDecoded, err := base64.StdEncoding.DecodeString(fmUnescaped)
	if err != nil {
		fmDecoded, err = base64.StdEncoding.DecodeString(fmEscaped)
		if err != nil {
			return "", fmt.Errorf("decode fm failed: %w", err)
		}
	}
	secretPrefix := strings.Split(string(fmDecoded), "_")[0]

	uidStr := getHuyaAnonymousUID()
	uidInt, _ := strconv.ParseInt(uidStr, 10, 64)
	wsTime := strconv.FormatInt(time.Now().Unix()+21600, 16)
	seqID := strconv.FormatInt(uidInt+time.Now().UnixMilli(), 10)
	secretHash := md5Hex(fmt.Sprintf("%s|%s|%s", seqID, ctype, tVal))
	wsSecret := md5Hex(fmt.Sprintf("%s_%s_%s_%s_%s", secretPrefix, uidStr, info.SStreamName, secretHash, wsTime))

	params := url.Values{}
	params.Set("wsSecret", wsSecret)
	params.Set("wsTime", wsTime)
	params.Set("seqid", seqID)
	params.Set("ctype", ctype)
	params.Set("ver", "1")
	fs := q.Get("fs")
	if fs == "" {
		fs = "bgct"
	}
	params.Set("fs", fs)
	params.Set("t", tVal)
	params.Set("u", uidStr)
	params.Set("ratio", ratio)

	for _, k := range []string{"txyp", "sphdcdn", "sphdDC", "sphd", "exsphd"} {
		if v := q.Get(k); v != "" {
			params.Set(k, v)
		}
	}

	base = strings.Replace(base, "http://", "https://", 1)
	return fmt.Sprintf("%s/%s.%s?%s", base, info.SStreamName, ext, params.Encode()), nil
}

func handleHuyaRoom(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimPrefix(r.URL.Path, "/huya/")
	roomID = strings.Trim(roomID, "/")
	if roomID == "" || strings.Contains(roomID, "/") {
		http.NotFound(w, r)
		return
	}

	infos, online, err := fetchHuyaRoomStreams(roomID)
	if err != nil {
		http.Error(w, "huya api error: "+err.Error(), http.StatusBadGateway)
		return
	}
	if !online {
		http.Error(w, "huya room offline or not found", http.StatusNotFound)
		return
	}

	qs := r.URL.Query()
	ratio := qs.Get("ratio")
	if ratio == "" {
		ratio = "0"
	}

	if strings.EqualFold(qs.Get("type"), "json") {
		res := map[string]map[string]string{"flv": {}, "hls": {}}
		for _, info := range infos {
			key := strings.ToLower(info.SCdnType) + "cdn"
			if u, e := buildHuyaURL(info, "flv", ratio); e == nil {
				res["flv"][key] = u
			}
			if u, e := buildHuyaURL(info, "hls", ratio); e == nil {
				res["hls"][key] = u
			}
		}
		writeJSON(w, r, res)
		return
	}

	media := strings.ToLower(qs.Get("media"))
	if media != "hls" {
		media = "flv"
	}

	targetCDN := huyaDefaultCDN
	if reqCDN := strings.ToLower(qs.Get("cdn")); reqCDN != "" {
		if mapped, ok := huyaCDNAlias[reqCDN]; ok {
			targetCDN = mapped
		}
	}

	byCDN := map[string]huyaStreamInfo{}
	for _, info := range infos {
		byCDN[strings.ToUpper(info.SCdnType)] = info
	}
	var chosen huyaStreamInfo
	found := false
	for _, c := range []string{targetCDN, "AL", "HS", "TX"} {
		if info, ok := byCDN[c]; ok {
			chosen = info
			found = true
			break
		}
	}
	if !found {
		chosen = infos[0]
	}

	streamURL, err := buildHuyaURL(chosen, media, ratio)
	if err != nil {
		http.Error(w, "huya sign error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Method == http.MethodHead {
		writeRedirect(w, streamURL)
		return
	}

	forceProxy := qs.Get("proxy") == "1" || strings.EqualFold(qs.Get("proxy"), "true")
	if media == "flv" && (forceProxy || (huyaAutoProxyUA && isBlockedUA(r.UserAgent()))) {
		streamProxy(w, r, streamURL, uaHYSDK, "https://www.huya.com/")
		return
	}

	writeRedirect(w, streamURL)
}

func fetchHuyaYQKList() []huyaListItem {
	huyaMu.RLock()
	if len(huyaM3UCache) > 0 && time.Since(huyaM3UTime) < 3*time.Minute {
		items := huyaM3UCache
		huyaMu.RUnlock()
		return items
	}
	huyaMu.RUnlock()

	const maxPages = 6
	results := make([][]huyaListItem, maxPages)
	var wg sync.WaitGroup
	for p := 1; p <= maxPages; p++ {
		wg.Add(1)
		go func(page int) {
			defer wg.Done()
			apiURL := fmt.Sprintf("https://www.huya.com/cache.php?m=LiveList&do=getLiveListByPage&gameId=2135&tagAll=0&page=%d", page)
			req, _ := http.NewRequest(http.MethodGet, apiURL, nil)
			req.Header.Set("User-Agent", uaWeb)
			resp, err := httpClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var out struct {
				Data struct {
					Datas []huyaListItem `json:"datas"`
				} `json:"data"`
			}
			if json.NewDecoder(resp.Body).Decode(&out) == nil {
				results[page-1] = out.Data.Datas
			}
		}(p)
	}
	wg.Wait()

	seen := map[string]bool{}
	var merged []huyaListItem
	for _, pageItems := range results {
		for _, item := range pageItems {
			if item.ProfileRoom == "" || seen[item.ProfileRoom] {
				continue
			}
			seen[item.ProfileRoom] = true
			merged = append(merged, item)
		}
	}

	if len(merged) > 0 {
		huyaMu.Lock()
		huyaM3UCache = merged
		huyaM3UTime = time.Now()
		huyaMu.Unlock()
	}
	return merged
}

func handleHuyaM3U(w http.ResponseWriter, r *http.Request) {
	items := fetchHuyaYQKList()
	base := baseURLFromReq(r)
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	for _, it := range items {
		title := sanitizeM3U(it.Introduction)
		if title == "" {
			title = sanitizeM3U(it.Nick)
		}
		group := sanitizeM3U(it.GameFullName)
		if group == "" {
			group = "虎牙一起看"
		}
		logo := sanitizeM3U(it.Avatar180)
		sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-logo=\"%s\" group-title=\"%s\",%s\n", logo, group, title))
		sb.WriteString(fmt.Sprintf("%s/huya/%s\n", base, it.ProfileRoom))
	}
	writeM3U(w, r, sb.String())
}
