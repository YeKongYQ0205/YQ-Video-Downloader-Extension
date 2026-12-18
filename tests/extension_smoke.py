"""用隔离的 Chromium 加载原样扩展，检查 MV3、弹窗、侧栏及版本。只在测试进程中模拟本机端口。"""
import argparse
import json
import os
from pathlib import Path
from shutil import copytree
from tempfile import TemporaryDirectory

from playwright.sync_api import sync_playwright


# 在打开任何界面前替换此测试浏览器内的本机连接，不接触日常浏览器或已注册的本地程序。
mock_host = r"""() => {
  const fake = name => {
    if (name!=='io.yq.video_batch') throw Error('宿主标识不匹配');
    const idle = {status:'idle',folder:'D:\\Demo',canSearch:true,canPlan:true,canChoose:true,canRefresh:true};
    let receive;
    const catalog=(phase,items=[],data={})=>queueMicrotask(()=>receive({
      status:'catalog',id:'offline',phase,total:2,items,...data
    }));
    return {
      onMessage:{addListener(fn){receive=fn; queueMicrotask(()=>fn(idle));}},
      onDisconnect:{addListener(){}},disconnect(){},
      postMessage(msg){
        if (msg.action==='refreshFolder') queueMicrotask(()=>receive(idle));
        if (msg.action==='search') {
          self.testLinks=msg.urls;
          catalog('searching',[{link:1,title:'上集',status:'pending',preselected:true}]);
          catalog('results',[{link:2,title:'下集',status:'pending'}]);
        }
        if (msg.action==='resolve') {
          self.testSelected=msg.selected;
          catalog('resolving',[],{targets:msg.selected,total:1});
          catalog('resolved',[{link:2,title:'下集',status:'preview',biliAccess:'guest'}],{completed:1,total:1});
        }
        if (msg.action==='edit') catalog('closed');
      }
    };
  };
  chrome.runtime.connectNative=fake;
  return chrome.runtime.connectNative===fake;
}"""


def check_mark(view, selector, filename="yq-crimson-a1-small.svg"):
    # 品牌图与旁边的文字共用一个可访问名称，图像本身不重复朗读。
    mark = view.locator(selector)
    mark.wait_for(state="visible")
    assert mark.get_attribute("src") == "icons/" + filename
    assert mark.evaluate("""async img => {
      await img.decode();
      return img.naturalWidth > 0 && img.width === img.height && img.alt === '';
    }"""), selector


def check_reconnect(view):
    # 测试不同断连状态依次切换时的提示，重连按钮仍通过后台与模拟端口通信。
    setup = view.locator("#setup")
    message = view.locator("#instructions")
    retry = view.locator("#reconnect")
    setup.evaluate("() => render({status:'blocked', message:'组件正在使用中。'})")
    assert message.inner_text() == "组件正在使用中。" and retry.is_visible()
    setup.evaluate("() => render({status:'idle', canPlan:true})")
    assert "重新加载" in message.inner_text() and retry.is_hidden()
    setup.evaluate("() => render({status:'offline'})")
    guidance = message.inner_text()
    assert "重新连接" in guidance and "检查并修复" in guidance and ".cmd" not in guidance.lower()
    assert view.locator("#connection").inner_text() == "未连接"
    retry.click()
    view.locator("#links").wait_for(state="visible")
    assert view.locator("#connection").inner_text() == "已连接"


def check(ext, chrome, version):
    manifest = json.loads((ext / "manifest.json").read_text(encoding="utf-8"))
    assert manifest["manifest_version"] == 3 and manifest["version"] == version
    assert manifest["version_name"] == "v" + version
    with TemporaryDirectory(prefix="yq-chromium-") as temp, sync_playwright() as pw:
        # Chromium 会生成规则索引，仅载入扩展的全新副本，原发行目录保持只读。
        folder = copytree(ext, Path(temp) / "extension")
        ctx = pw.chromium.launch_persistent_context(
            str(Path(temp) / "profile"), executable_path=chrome, headless=True, offline=True,
            args=[f"--disable-extensions-except={folder}", f"--load-extension={folder}",
                  "--disable-background-networking", "--disable-component-update", "--disable-sync", "--no-first-run"],
        )
        try:
            ctx.set_default_timeout(10000)
            worker = ctx.service_workers[0] if ctx.service_workers else ctx.wait_for_event("serviceworker")
            origin = "chrome-extension://lbejlpnolbjlimbdplmfjokcigkgepkd/"
            assert worker.url == origin + "worker.js"
            assert worker.evaluate(mock_host)
            assert worker.evaluate("chrome.runtime.getManifest().version") == version
            assert worker.evaluate("chrome.runtime.getManifest().version_name") == "v" + version
            assert "bili_playback" in worker.evaluate("chrome.declarativeNetRequest.getEnabledRulesets()")
            # 扩展管理页和工具栏共用同一组 PNG，在真实扩展环境中核对每种尺寸。
            assert manifest["icons"] == manifest["action"]["default_icon"]
            sizes = worker.evaluate("""async () => {
              const icons = chrome.runtime.getManifest().icons;
              return Promise.all(Object.entries(icons).map(async ([size, path]) => {
                const response = await fetch(chrome.runtime.getURL(path));
                const image = await createImageBitmap(await response.blob());
                const valid = image.width === Number(size) && image.height === Number(size);
                image.close();
                return valid ? Number(size) : 0;
              }));
            }""")
            assert sorted(sizes) == [16, 24, 32, 48, 64, 128, 256], sizes
            errors = []
            for name, panel in [("popup.html", False), ("sidepanel.html", True)]:
                page = ctx.new_page()
                page.on("pageerror", lambda err: errors.append(str(err)))
                page.set_viewport_size({"width": 320 if panel else 480, "height": 620})
                page.goto(origin + name)
                view = page.frame_locator("iframe") if panel else page
                view.locator("#links").wait_for(state="visible")
                check_reconnect(view)
                print("PASS", name, "保留具体错误、旧后台提示、断连引导和重新连接")
                if panel:
                    check_mark(view, "#panelWelcome .mark", "yq-crimson-a1.svg")
                    check_mark(view, ".signature .mark")
                else:
                    check_mark(view, "#logo")
                view.locator("#settings").click()
                assert view.locator("#release").inner_text().strip() == "v" + version
                check_mark(view, "#version .mark")
                check_mark(view, ".signature .mark")
                view.locator("#back").click()
                if not panel:
                    # 对未插入文档的卡片检查最终图片属性。仅使用测试域名和离线配置。
                    images = page.evaluate("""() => {
                      const row=videoRow('resultRow',1);
                      return ['https://cover.example.test/p.jpg','https://127.0.0.1/a',
                        'https://[::1]/b','https://localhost./c','https://user@cover.example.test/d',
                        'https://home.local/e','https://192.168.1.1/test','https://0x7f000001/g',
                        'https://single-label/h','http://cover.example.test/x'].map(thumbnail=>{
                        fillVideo(row,{link:1,thumbnail,title:'<b>标题</b>'});
                        if (row.querySelector('.title b')) throw Error('标题被当成 HTML');
                        return row.querySelector('img').getAttribute('src');
                      });
                    }""")
                    assert images == ["https://cover.example.test/p.jpg"] + [None]*9, "unexpected automatic cover address"
                    # 使用本地 data: 测试内容策略，避免加载任何远端资源。
                    blocked = page.evaluate("""async () => {
                      const seen=new Set();
                      document.addEventListener('securitypolicyviolation',e=>seen.add(e.effectiveDirective));
                      const frame=document.createElement('iframe');
                      frame.hidden=true;
                      frame.src='data:text/html,offline';
                      document.body.append(frame);
                      const icon=new Image();
                      icon.src='data:image/png;base64,AA==';
                      for (let i=0;i<30 && seen.size<2;i++) await new Promise(r=>setTimeout(r,20));
                      frame.remove();
                      return [...seen];
                    }""")
                    assert {"img-src","frame-src"}.issubset(blocked), blocked
                    view.locator("#links").fill("https://example.test/片段（上）.mp4,https://example.test/2.mp4")
                    view.locator("#start").click()
                    received = worker.evaluate("""async()=>{
                      for (let n=0;n<60 && !self.testLinks;n++) await new Promise(r=>setTimeout(r,25));
                      return (self.testLinks||[]).map(x=>decodeURI(x));
                    }""")
                    assert received == ["https://example.test/片段（上）.mp4", "https://example.test/2.mp4"]
                    # 另一界面从后台恢复整表，再双向传送单行回执。仅本机端口由测试替代。
                    view.locator("#selectedCount", has_text="1 / 2").wait_for()
                    peer = ctx.new_page()
                    peer.on("pageerror", lambda err: errors.append(str(err)))
                    peer.goto(origin + "sidepanel.html")
                    side = peer.frame_locator("iframe")
                    side.locator("#selectedCount", has_text="1 / 2").wait_for()
                    side.locator(".pick").first.uncheck()
                    view.locator("#selectedCount", has_text="0 / 2").wait_for()
                    view.locator(".pick").last.check()
                    side.locator(".pick:checked[value='2']").wait_for()
                    side.locator("#resolve").click()
                    for surface in (view, side):
                        surface.locator("#selectedCount", has_text="0 / 1").wait_for()
                        assert surface.locator(".pick").last.is_disabled()
                        assert surface.locator("#download").is_disabled()
                        assert "1 项仅可试看" in surface.locator("#biliSummary").inner_text()
                    assert worker.evaluate("self.testSelected") == [2]
                    side.locator("#edit").click()
                    view.locator("#links").wait_for()
                    assert view.locator("#links").input_value().endswith("/2.mp4")
                    peer.close()
                    print("PASS MV3 双窗口恢复、勾选同步、局部解析、试看撤选、返回草稿")
                page.close()
                print("PASS", name, version)
            assert not errors, errors[:2]
        finally:
            ctx.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--chrome", default=os.environ.get("YQ_REVIEW_CHROME"))
    parser.add_argument("--extension", type=Path, default=Path(__file__).resolve().parents[1] / "extension")
    parser.add_argument("--version", required=True)
    args = parser.parse_args()
    check(args.extension, args.chrome, args.version)
