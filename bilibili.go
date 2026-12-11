package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type biliListItem struct {
	RoomID   int    `json:"roomid"`
	Uname    string `json:"uname"`
	Title    string `json:"title"`
	Face     string `json:"face"`
	AreaName string `json:"area_name"`
}

var (
	biliMu       sync.RWMutex
	biliM3UCache []biliListItem
	biliM3UTime  time.Time
)

func fetchBiliPlayURL(roomID, qn, media string) (string, error) {
	apiURL := fmt.Sprintf(
		"https://api.live.bilibili.com/xlive/web-room/v2/index/getRoomPlayInfo?room_id=%s&protocol=0,1&format=0,1,2&codec=0,1&qn=%s&platform=web&ptype=8",
		url.QueryEscape(roomID),
		url.QueryEscape(qn),
	)
	req, _ := http.NewRequest(http.MethodGet, apiURL, nil)
	req.Header.Set("User-Agent", uaWeb)
	req.Header.Set("Referer", "https://live.bilibili.com/"+roomID)

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var out struct {
		Code int `json:"code"`
		Data struct {
			LiveStatus  int `json:"live_status"`
			PlayurlInfo struct {
				Playurl struct {
					Stream []struct {
						ProtocolName string `json:"protocol_name"`
						Format       []struct {
							FormatName string `json:"format_name"`
							Codec      []struct {
								CodecName string `json:"codec_name"`
								BaseURL   string `json:"base_url"`
								URLInfo   []struct {
									Host  string `json:"host"`
									Extra string `json:"extra"`
								} `json:"url_info"`
							} `json:"codec"`
						} `json:"format"`
					} `json:"stream"`
				} `json:"playurl"`
			} `json:"playurl_info"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Code != 0 || out.Data.LiveStatus != 1 {
		return "", nil
	}

	wantProto := "http_stream"
	if media == "hls" {
		wantProto = "http_hls"
	}

	var fallback string
	for _, st := range out.Data.PlayurlInfo.Playurl.Stream {
		for _, f := range st.Format {
			for _, c := range f.Codec {
				if len(c.URLInfo) == 0 {
					continue
				}
				u := c.URLInfo[0].Host + c.BaseURL + c.URLInfo[0].Extra
				if fallback == "" {
					fallback = u
				}
				if st.ProtocolName == wantProto {
					return u, nil
				}
			}
		}
	}
	return fallback, nil
}

func handleBiliRoom(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimPrefix(r.URL.Path, "/bilibili/")
	roomID = strings.TrimPrefix(roomID, "/bili/")
	roomID = strings.Trim(roomID, "/")
	if roomID == "" || strings.Contains(roomID, "/") {
		http.NotFound(w, r)
		return
	}

	qs := r.URL.Query()
	qn := qs.Get("qn")
	if qn == "" {
		qn = "10000"
	}
	media := strings.ToLower(qs.Get("media"))
	if media != "hls" {
		media = "flv"
	}

	streamURL, err := fetchBiliPlayURL(roomID, qn, media)
	if err != nil {
		http.Error(w, "bilibili api error: "+err.Error(), http.StatusBadGateway)
		return
	}
	if streamURL == "" {
		http.Error(w, "bilibili room offline or not found", http.StatusNotFound)
		return
	}

	if strings.EqualFold(qs.Get("type"), "json") {
		writeJSON(w, r, map[string]string{"url": streamURL})
		return
	}
	if r.Method != http.MethodHead && (qs.Get("proxy") == "1" || strings.EqualFold(qs.Get("proxy"), "true")) {
		streamProxy(w, r, streamURL, uaWeb, "https://live.bilibili.com/"+roomID)
		return
	}

	writeRedirect(w, streamURL)
}

func fetchBiliList() []biliListItem {
	biliMu.RLock()
	if len(biliM3UCache) > 0 && time.Since(biliM3UTime) < 3*time.Minute {
		items := biliM3UCache
		biliMu.RUnlock()
		return items
	}
	biliMu.RUnlock()

	areas := []struct {
		id   int
		name string
	}{
		{2, "网游"},
		{6, "单机游戏"},
		{3, "手游"},
		{1, "娱乐"},
		{13, "赛事"},
		{9, "虚拟主播"},
	}

	results := make([][]biliListItem, len(areas))
	var wg sync.WaitGroup
	for idx, area := range areas {
		wg.Add(1)
		go func(i, areaID int, areaName string) {
			defer wg.Done()
			apiURL := fmt.Sprintf("https://api.live.bilibili.com/room/v3/area/getRoomList?parent_area_id=%d&page=1&page_size=40&sort_type=online", areaID)
			req, _ := http.NewRequest(http.MethodGet, apiURL, nil)
			req.Header.Set("User-Agent", uaWeb)
			resp, err := httpClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var out struct {
				Code int `json:"code"`
				Data struct {
					List []biliListItem `json:"list"`
				} `json:"data"`
			}
			if json.NewDecoder(resp.Body).Decode(&out) == nil && out.Code == 0 {
				for j := range out.Data.List {
					if out.Data.List[j].AreaName == "" {
						out.Data.List[j].AreaName = areaName
					}
				}
				results[i] = out.Data.List
			}
		}(idx, area.id, area.name)
	}
	wg.Wait()

	seen := map[int]bool{}
	var merged []biliListItem
	for _, list := range results {
		for _, item := range list {
			if item.RoomID == 0 || seen[item.RoomID] {
				continue
			}
			seen[item.RoomID] = true
			merged = append(merged, item)
		}
	}

	if len(merged) > 0 {
		biliMu.Lock()
		biliM3UCache = merged
		biliM3UTime = time.Now()
		biliMu.Unlock()
	}
	return merged
}

func handleBiliM3U(w http.ResponseWriter, r *http.Request) {
	items := fetchBiliList()
	base := baseURLFromReq(r)
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	for _, it := range items {
		title := sanitizeM3U(it.Title)
		if title == "" {
			title = sanitizeM3U(it.Uname)
		}
		group := sanitizeM3U(it.AreaName)
		if group == "" {
			group = "B站直播"
		}
		logo := sanitizeM3U(it.Face)
		sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-logo=\"%s\" group-title=\"%s\",%s\n", logo, group, title))
		sb.WriteString(fmt.Sprintf("%s/bilibili/%d\n", base, it.RoomID))
	}
	writeM3U(w, r, sb.String())
}
