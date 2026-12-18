package main

// 本地组件名称要与 worker.js 一致，扩展 ID 必须与清单公钥和 bilibili 请求规则匹配。
// origin 限制可连接的扩展来源，stateDirectory 决定旧任务和目录偏好的查找位置。
const (
	appName        = "io.yq.video_batch"
	appVersion     = "1.0.1" // 公开请求使用的版本，与扩展清单保持一致。
	extensionID    = "lbejlpnolbjlimbdplmfjokcigkgepkd"
	origin         = "chrome-extension://" + extensionID + "/"
	stateDirectory = "VideoBatch"
)
