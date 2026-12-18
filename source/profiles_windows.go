package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// 每个新版会话同时保留旧版安装锁和浏览器组标记。只有旧锁而没有组标记时，
// 占用者是安装程序或旧版宿主，不允许加入。调用方在短期登记锁内完成两次检查。
func (p locations) joinBrowsers() (func(), error) {
	leave, busy, err := mutexRef(p.work)
	if err != nil {
		return nil, err
	}
	drop, browsers, err := mutexRef(p.work + ".browsers")
	if err != nil {
		leave()
		return nil, err
	}
	release := func() {
		drop()
		leave()
	}
	if busy && !browsers {
		release()
		return nil, errInUse
	}
	return release, nil
}

// reserveProfile 只在登记期间串行，整个会话只独占自己的配置。锁名不依赖旧版任务是否存在。
func (p locations) reserveProfile(id string, incognito bool) (locations, func(), error) {
	if !profilePattern.MatchString(id) || filepath.Base(p.work) != "active" {
		return locations{}, nil, errors.New("invalid profile or data path")
	}
	q := p
	q.work += "-" + id
	if err := q.checkWork(); err != nil {
		return locations{}, nil, err
	}
	registered, err := briefLock(p.work + ".register")
	if err != nil {
		return locations{}, nil, err
	}
	defer registered()
	leave, err := p.joinBrowsers()
	// 最后一个会话退出时先关闭组标记，再释放旧版锁。遇到这个短窗口时重新检查。
	for retry := 0; err == errInUse && retry < 4; retry++ {
		time.Sleep(15 * time.Millisecond)
		leave, err = p.joinBrowsers()
	}
	if err != nil {
		return locations{}, nil, err
	}
	unlock, err := exclusive(q.work)
	if err != nil {
		leave()
		return locations{}, nil, err
	}
	release := func() {
		unlock()
		leave()
	}
	if !incognito {
		legacy, err := p.claimLegacy(id, q.work)
		if err != nil {
			release()
			return locations{}, nil, err
		}
		if legacy {
			if err := p.checkWork(); err != nil {
				release()
				return locations{}, nil, err
			}
			q = p
		}
	}
	return q, release, nil
}

// 旧版分片目录与 active 的路径摘要绑定。只登记一次归属，不移动任务或分片，
// 即使重启时另一个配置先连接，也只允许最初接管的配置使用这个目录。
func (p locations) claimLegacy(id, profileWorkDir string) (bool, error) {
	// 回退后再升级，已有任务的配置仍优先使用自己的记录。旧任务留给空闲的普通配置。
	if _, err := os.Lstat(filepath.Join(profileWorkDir, "task.json")); !os.IsNotExist(err) {
		return false, err
	}
	name := filepath.Join(filepath.Dir(p.work), "legacy-profile.json")
	data, err := readStateFile(name, 1024)
	if err == nil {
		var owner string
		if json.Unmarshal(data, &owner) != nil || !profilePattern.MatchString(owner) {
			return false, errors.New("invalid legacy owner")
		}
		return owner == id, nil
	}
	if !os.IsNotExist(err) {
		return false, err
	}
	// 此处只核对旧记录的位置和文件类型。内容留给归属配置的 session 验证，
	// 避免一份损坏的 JSON 令所有新配置都无法打开。
	if err := p.checkWork(); err != nil {
		return false, err
	}
	record := filepath.Join(p.work, "task.json")
	if err := stateFile(record); err != nil {
		return false, err
	}
	if _, err := os.Lstat(record); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, saveJSON(name, id)
}
