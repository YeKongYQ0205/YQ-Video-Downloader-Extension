package main

import "slices"

// 预览和真正提交共用本机校验。链接、文件名与容量都由已验证的目录生成。
// 编号和版本随回执返回，后台只将本轮结果交给发起请求的窗口。
type downloadPlan struct {
	spacePlan
	Duplicates []int  `json:"duplicates,omitempty"`
	Confirm    bool   `json:"confirm,omitempty"`
	Example    string `json:"example,omitempty"`
	Warning    string `json:"warning,omitempty"`
}

func (req request) reply(plan downloadPlan) view {
	return view{Status: "plan", ID: req.ID, Ticket: req.Ticket, Round: req.Round, Revision: req.Revision, Plan: &plan}
}

func (req request) without(links []int) request {
	skip := make(map[int]bool, len(links))
	for _, n := range links {
		skip[n] = true
	}
	picked, formats := req.Selected, req.Formats
	req.Selected = nil
	req.Formats = map[int]int{}
	for _, n := range picked {
		if skip[n] {
			continue
		}
		req.Selected = append(req.Selected, n)
		if option, ok := formats[n]; ok {
			req.Formats[n] = option
		}
	}
	return req
}

// 预览本身没有写操作，提交时重新核对成品，不能信任旧窗口发来的跳过列表。
func (p locations) review(c *videoCatalog, req request, root string, h downloadHistory) (task, downloadPlan) {
	var result downloadPlan
	if !validNaming(req.Naming) {
		result.Block = namingHelp
		return task{}, result
	}
	t, ok := c.selection(req)
	if !ok || !validOptions(req.Concurrency, req.Quality) {
		result.Block = "请在当前检索结果中选择视频，并检查画质和并发数。"
		return task{}, result
	}
	find := h.previewDuplicates
	if req.Action == "startSelected" {
		find = h.duplicates
	}
	links, err := find(t, req.Selected)
	if err != nil {
		result.Warning = historyWarning
	}
	result.Duplicates = links
	if req.Action == "startSelected" {
		switch {
		case len(links) == 0 && (req.Repeat != "" || len(req.Duplicates) != 0):
			result.Block = "已保存的文件发生变化，请重新确认下载。"
			return task{}, result
		case len(links) == 0:
		case !slices.Equal(links, req.Duplicates) || req.Repeat != "skip" && req.Repeat != "again":
			result.Confirm = true
		case req.Repeat == "skip":
			filtered := req.without(links)
			if len(filtered.Selected) == 0 {
				result.Block = "所选视频均已保存，本次已全部跳过。"
				return task{}, result
			}
			if t, ok = c.selection(filtered); !ok {
				result.Block = "勾选已变化，请重新确认。"
				return task{}, result
			}
		}
	}
	t.Root, t.Concurrency, t.Quality, t.Notify = root, req.Concurrency, req.Quality, req.Notify
	result.spacePlan = p.measureSpace(t, readSpace)
	if t.Naming != "" {
		result.Example = t.stem(0, 0, "")
	}
	return t, result
}
