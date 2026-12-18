package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	dyNetwork    = errors.New("抖音视频传输中断，请检查网络或在网页播放后重试。")
	dyStorage    = errors.New("无法写入抖音视频，请检查磁盘空间和文件夹权限。")
	dyIncomplete = errors.New("视频分辨率、音轨或时长不完整，请重新检索或选择其他画质。")
	dyRestart    = errors.New("需从头获取当前轨道")
)

// dyPiece 只在内存中携带本次可用的播放地址。签名刷新后有相同文件标识才允许续传。
// 没有文件标识时仅复用同一个地址的分片，不通过尺寸猜测两个流能否拼接。
type dyPiece struct {
	size   int64
	fileID string
	urls   []string
}

func (s dyPiece) path(dir, id, part string) string {
	key := s.fileID
	if key == "" {
		key = s.urls[0]
	}
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d/%s", id, part, s.size, key)))
	return filepath.Join(dir, fmt.Sprintf("dy-%x.part", hash[:16]))
}

// dyFetch 从同一条轨道的备用线路继续。网络错误只返回固定提示，
// 防止 net/http 报错时把整条临时网址传给界面或写进日志。
func dyFetch(ctx context.Context, rt http.RoundTripper, s dyPiece, path string, progress func(int64)) error {
	client := &http.Client{Transport: rt, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 4 || !dyMedia(req.URL.String()) {
			return http.ErrUseLastResponse
		}
		req.Header.Set("Referer", "https://www.douyin.com/")
		return nil
	}}
	for _, src := range dySources(s.urls) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := dyFetchURL(ctx, client, s, src, path, false, progress)
		if err == dyRestart && ctx.Err() == nil {
			// 版本变化或区间不匹配时仅允许一次无 Range 的完整请求。
			err = dyFetchURL(ctx, client, s, src, path, true, progress)
		}
		if err != dyNetwork {
			return err
		}
	}
	return dyNetwork
}

// 检查 MP4 的文件类型盒。即使服务器用 200 状态返回了验证页，也不能把 HTML 当视频。
func dyMP4(head []byte) bool {
	return len(head) >= 12 && string(head[4:8]) == "ftyp"
}

func dyOffset(path string, want int64) (int64, error) {
	if stateFile(path) != nil {
		return 0, dyStorage
	}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, dyStorage
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return 0, dyStorage
	}
	var head [12]byte
	if stat.Size() > dyMaxBytes || (want > 0 && stat.Size() > want) {
		return 0, dyIncomplete
	}
	if _, err := io.ReadFull(file, head[:]); err != nil || !dyMP4(head[:]) {
		return 0, nil
	}
	return stat.Size(), nil
}

// 断点只保存身份和强校验器的摘要及总长，绝不把签名地址和原始 ETag 写入磁盘。
type dyCheckpoint struct {
	Resource string `json:"resource"`
	Tag      string `json:"tag,omitempty"`
	Total    int64  `json:"total,omitempty"`
}

func (s dyPiece) resource(src string) string {
	key := "url:" + src
	if s.fileID != "" {
		key = "id:" + s.fileID
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

func dyStrongTag(header http.Header) string {
	tag := strings.TrimSpace(header.Get("ETag"))
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' || strings.Contains(tag[1:len(tag)-1], `"`) {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(tag)))
}

// 老分片若没有稳定身份，不猜测它来自哪条线路。未知大小可从上次响应的总长恢复。
func (s dyPiece) resume(src, path string) (int64, dyCheckpoint, error) {
	start := dyCheckpoint{Resource: s.resource(src), Total: s.size}
	offset, err := dyOffset(path, s.size)
	if err != nil || offset == 0 {
		return 0, start, err
	}
	meta := path + ".json"
	b, err := readStateFile(meta, 1024)
	if os.IsNotExist(err) {
		if s.fileID != "" {
			return offset, start, nil
		}
		return 0, start, nil
	}
	if err != nil {
		return 0, start, dyStorage
	}
	var old dyCheckpoint
	if json.Unmarshal(b, &old) != nil || old.Resource != start.Resource || old.Total < 0 || old.Total > dyMaxBytes ||
		old.Total > 0 && (offset > old.Total || s.size > 0 && s.size != old.Total) {
		return 0, start, nil
	}
	if start.Total == 0 {
		start.Total = old.Total
	}
	// 没有文件标识也没有强校验器时只复用已完成的同地址文件，不能盲目拼接半份内容。
	if s.fileID == "" && old.Tag == "" && offset != start.Total {
		return 0, start, nil
	}
	start.Tag = old.Tag
	return offset, start, nil
}

// 续传只接受从已存偏移开始、总长度一致的 206。若服务器忽略 Range 并返回 200，
// 先检验新响应确为 MP4，再从头重写本任务的临时分片，避免在旧数据尾部重复追加。
func dyFetchURL(ctx context.Context, client *http.Client, s dyPiece, src, path string, restart bool, progress func(int64)) error {
	offset := int64(0)
	checkpoint := dyCheckpoint{Resource: s.resource(src), Total: s.size}
	if !restart {
		var err error
		offset, checkpoint, err = s.resume(src, path)
		if err != nil {
			return err
		}
	}
	want := checkpoint.Total
	if want > 0 && offset == want {
		progress(offset)
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	const timeout = 35 * time.Second
	timer := time.AfterFunc(timeout, cancel)
	defer timer.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return dyNetwork
	}
	req.Header.Set("Referer", "https://www.douyin.com/")
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := client.Do(req)
	if err != nil {
		return dyNetwork
	}
	defer resp.Body.Close()
	tag := dyStrongTag(resp.Header)
	if offset > 0 && (resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) && checkpoint.Tag != "" && checkpoint.Tag != tag {
		return dyRestart
	}
	if offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		// 只接受服务器精确确认的 EOF，仍需通过后续媒体核验。其他 416 重新取全量。
		if resp.Header.Get("Content-Range") != fmt.Sprintf("bytes */%d", offset) || want > 0 && want != offset {
			return dyRestart
		}
		checkpoint.Total = offset
		if saveJSON(path+".json", checkpoint) != nil {
			return dyStorage
		}
		progress(offset)
		return nil
	}
	if typ := strings.ToLower(resp.Header.Get("Content-Type")); strings.HasPrefix(typ, "text/") || strings.Contains(typ, "json") {
		return dyNetwork
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		var from, to, total int64
		raw := resp.Header.Get("Content-Range")
		if n, err := fmt.Sscanf(raw, "bytes %d-%d/%d", &from, &to, &total); n != 3 || err != nil ||
			raw != fmt.Sprintf("bytes %d-%d/%d", from, to, total) || from != offset || to < from || total <= to || total > dyMaxBytes ||
			want > 0 && want != total || resp.ContentLength >= 0 && resp.ContentLength != to-from+1 {
			return dyNetwork
		}
		want = total
	case http.StatusOK:
		offset = 0
		want = s.size
		if resp.ContentLength > dyMaxBytes || want > 0 && resp.ContentLength >= 0 && resp.ContentLength != want {
			return dyNetwork
		}
		if want == 0 && resp.ContentLength > 0 {
			want = resp.ContentLength
		}
	default:
		return dyNetwork
	}
	input := bufio.NewReaderSize(resp.Body, 128<<10)
	if offset == 0 {
		head, err := input.Peek(12)
		if err != nil || !dyMP4(head) {
			return dyNetwork
		}
	}
	if stateFile(path+".json") != nil {
		return dyStorage
	}
	file, err := openPiece(path, offset)
	if err != nil {
		return dyStorage
	}
	defer file.Close()
	checkpoint.Total, checkpoint.Tag = want, tag
	if saveJSON(path+".json", checkpoint) != nil {
		return dyStorage
	}
	buf := make([]byte, 128<<10)
	progress(offset)
	for {
		n, readErr := input.Read(buf)
		if ctx.Err() != nil {
			return dyNetwork
		}
		if n > 0 {
			timer.Reset(timeout)
			offset += int64(n)
			if offset > dyMaxBytes || want > 0 && offset > want {
				return dyNetwork
			}
			if _, err := file.Write(buf[:n]); err != nil {
				return dyStorage
			}
			progress(offset)
		}
		if readErr != nil {
			if readErr != io.EOF || offset == 0 || want > 0 && want != offset {
				return dyNetwork
			}
			if file.Sync() != nil {
				return dyStorage
			}
			if want == 0 {
				checkpoint.Total = offset
				if saveJSON(path+".json", checkpoint) != nil {
					return dyStorage
				}
			}
			return nil
		}
	}
}

// douyinAttempt 纳入原有队列的暂停、重试、合并和归档流程。每次进入都按作品号重新取址，
// 整个传输过程中不把媒体参数交给命令行、任务记录或扩展的历史列表。
func douyinAttempt(ctx context.Context, p locations, t task, i int, v *view, report func(view), rt http.RoundTripper) error {
	fail := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		v.Message = err.Error()
		return err
	}
	v.Total = 1
	if p.ownedParts(t.ID) != nil || storagePath(p.out(t)) != nil || stateFile(p.archive(t.ID, i)) != nil {
		return fail(dyStorage)
	}
	if p.verifiedCount(t, i) == 1 {
		return nil
	}
	plan, msg := douyinPrepare(ctx, t, i)
	if msg != "" {
		return fail(errors.New(msg))
	}
	track := plan.track
	v.Title, v.Duration, v.Thumbnail, v.Format = plan.item.Title, plan.item.Duration, plan.item.Thumbnail, plan.item.Format
	v.Status, v.Message = "downloading", ""
	v.Bytes, v.Size, v.Speed, v.ETA = 0, plan.item.Size, 0, 0
	report(*v)
	dir := p.parts(t.ID)
	if len(t.URLs) > 1 && t.Concurrency != 0 {
		dir = filepath.Join(dir, fmt.Sprintf("%02d", i+1))
	}
	if storagePath(dir) != nil || os.MkdirAll(dir, 0700) != nil {
		return fail(dyStorage)
	}
	if reason := p.transferBlock(t, i, dir, estimateItem(plan.item, plan.item.Preferred), 0); reason != "" {
		return fail(errors.New(reason))
	}
	parts := []dyPiece{{track.Size, track.FileID, track.URLs}}
	if track.Split {
		parts = append(parts, dyPiece{track.Audio.Size, track.Audio.FileID, track.Audio.URLs})
	}
	var paths []string
	for j, part := range parts {
		path := part.path(dir, plan.id, fmt.Sprintf("%s-%s-%d", track.selector(), track.Codec, j))
		paths = append(paths, path)
		base := v.Bytes
		last := time.Now()
		previous := base
		progress := func(done int64) {
			v.Bytes = base + done
			now := time.Now()
			if done == 0 || now.Sub(last) < 400*time.Millisecond {
				return
			}
			v.Speed = max(0, int64(float64(v.Bytes-previous)/now.Sub(last).Seconds()))
			v.ETA = 0
			if v.Speed > 0 && v.Size > v.Bytes {
				v.ETA = (v.Size - v.Bytes) / v.Speed
			}
			previous, last = v.Bytes, now
			report(*v)
		}
		if err := dyFetch(ctx, rt, part, path, progress); err != nil {
			return fail(err)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	v.Status, v.Size, v.Speed, v.ETA = "merging", v.Bytes, 0, 0
	report(*v)
	if err := dyFinish(ctx, p, t, i, plan, paths); err != nil {
		return fail(err)
	}
	return nil
}
