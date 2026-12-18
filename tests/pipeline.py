"""离线端到端测试。真实弹窗、侧栏、后台和 Go 管道，浏览器端口由本机驱动转接。"""
from pathlib import Path
from http.server import ThreadingHTTPServer, SimpleHTTPRequestHandler
from threading import Thread, Timer
from functools import partial
from playwright.sync_api import sync_playwright
import json
import os
import struct
import subprocess
import tempfile

from popup import init_js, page_url, root

first_video = "第一集（起点）.mp4"


class Handler(SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass


def run(pw, work, site):
    # 端口按浏览器实际行为复制消息，两个界面先各自操作，再统一交给后台确认。
    ctx = pw.chromium.launch(executable_path=os.getenv('YQ_REVIEW_CHROME'),headless=True).new_context(offline=True)
    errors=[]
    ctx.on("page",lambda p:p.on("pageerror",lambda err: errors.append(str(err))))
    bg=ctx.new_page()
    (work/"worker.html").write_text("<!doctype html><title>Offline test</title>",encoding="utf-8")
    bg.goto((work/"worker.html").as_uri())
    bg.evaluate("""()=>{
        const signal=()=>{let handlers=[];return {addListener:fn=>handlers.push(fn),send:value=>handlers.forEach(f=>f(value))}};
        const makePort=()=>({onMessage:signal(),onDisconnect:signal(),out:[],postMessage(m){this.out.push(structuredClone(m))},disconnect(){this.onDisconnect.send()}});
        window.local=makePort();
        window.surfaces=[makePort(),makePort()];
        const onConnect=signal(),getURL=x=>'chrome-extension://test/'+x;
        window.chrome=window.chrome||{};
        Object.assign(chrome,{
            runtime:{id:'test', onConnect,getURL,connectNative:()=>local},
            permissions:{async contains(){return false}},
            extension:{inIncognitoContext:false},
            action:{setBadgeText(){},setBadgeBackgroundColor(){},setTitle(){}}
        });
        window.importScripts=()=>{};
        window.startPorts=()=>surfaces.forEach((p,i)=>{
             p.name='popup';p.sender={id:'test',url:getURL(i?'popup.html?panel=1':'popup.html')};onConnect.send(p);
        });
    }""")
    for name in ['catalog.js','bili.js','douyin.js','douyin-worker.js','worker.js']:
        bg.add_script_tag(path=str(root/"extension"/name))
    ui=[]
    for i in (0,1):
        page=ctx.new_page()
        page.set_default_timeout(5000)
        page.add_init_script(init_js.replace('return {id:1}', 'return {id:'+str(i+1)+'}'))
        page.set_viewport_size({'width':360 if i else 480,'height':700 if i else 600})
        page.goto(page_url+('?panel=1' if i else ''))
        ui.append(page)
    a,b=ui
    bg.evaluate("()=>startPorts()")
    env=dict(os.environ,YQ_TEST_PROFILE_ROOT=str(work),NO_PROXY='*')
    proc=subprocess.Popen([os.environ['YQ_TEST_BINARY'],'-test.run=^TestProfileSessionProcess$'],
            env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,creationflags=subprocess.CREATE_NO_WINDOW)
    timer=Timer(75,proc.kill)
    timer.start()
    frames=0
    maxBytes=0

    # 使用 Go 的专用测试入口，避免读取实际个人资料。管道协议与发行组件相同。
    def host_commands():
        cmds=bg.evaluate('()=>local.out.splice(0)')
        for command in cmds:
            data=json.dumps(command,ensure_ascii=False).encode('utf-8')
            proc.stdin.write(struct.pack('<I',len(data))+data)
            proc.stdin.flush()
        return [c['action'] for c in cmds]

    def flush():
        for i,page in enumerate(ui):
            frames=page.evaluate('()=>sent.splice(0)')
            bg.evaluate('([n,msgs])=>msgs.forEach(m=>surfaces[n].onMessage.send(m))',[i,frames])
        for i,page in enumerate(ui):
            frames=bg.evaluate('(n)=>surfaces[n].out.splice(0)',i)
            if frames:
                page.evaluate('msgs=>msgs.forEach(m=>recv(m))',frames)
        return host_commands()

    def reply():
        nonlocal frames,maxBytes
        head=proc.stdout.read(4)
        assert len(head)==4,("host stopped",proc.poll())
        n,=struct.unpack('<I',head)
        assert 0<n<1024*1024,n
        maxBytes=max(maxBytes,n);frames+=1
        data=json.loads(proc.stdout.read(n))
        bg.evaluate('data=>local.onMessage.send(data)',data)
        return data

    def until(want):
        for i in range(250):
            v=reply()
            flush()
            if v.get('phase')==want or v['status']==want: return v
            assert v['status'] not in ('note','failed','blocked','done'),(want,v['status'],v.get('message',''))
        raise AssertionError(want)
    try:
        assert reply().get('needsProfile')
        bg.wait_for_function("()=>local.out.length>0",timeout=4000)
        assert host_commands()==['profile']
        until('idle')
        urls=[site+'/'+s for s in [first_video,'second.mp3','third.m4a']]
        a.locator('#links').fill('\n'.join(urls))
        flush()
        assert b.locator('#links').input_value().splitlines()==urls
        a.locator('#start').click()
        assert 'search' in flush()
        until('results')
        assert [p.locator('.pick').count() for p in ui]==[3,3]
        a.locator('.pick').nth(0).check()
        b.locator('.pick').nth(1).check()
        flush()
        assert all(p.locator('.pick:checked').count()==2 for p in ui)
        print('OK real worker <-> two views, merged simultaneous changes')
        a.locator('#resolve').click()
        assert 'resolve' in flush()
        first_round=until('resolving')
        assert first_round.get('targets')==[1,2] and first_round['total']==2
        until('resolved')
        states=[p.locator('.resolution').evaluate_all('els=>els.map(e=>e.dataset.state)') for p in ui]
        assert all(s==['resolved','resolved','pending'] for s in states),states
        print('OK selected-only resolution in both views, unselected item untouched')
        # 故意让 B 在收到 A 的最后一次变化前提交一次。
        a.locator('.pick').nth(2).check()
        b.locator('#download').click()
        assert 'startSelected' not in flush()
        assert b.locator('#note').is_visible() and all(p.locator('.pick:checked').count()==3 for p in ui)
        print('OK stale submission blocked, both views refreshed')
        # 只在测试临时目录模拟另一个浏览器修改保存位置。
        new=work/"新位置 & 同步"
        new.mkdir()
        f=work/"YQ"/"VideoBatch"/"folder.json"
        f.parent.mkdir(exist_ok=True,parents=True)
        f.write_text(json.dumps(str(new)),encoding="utf-8")
        b.locator('#download').click()
        assert 'startSelected' in flush()
        assert until('idle').get('warning')
        assert str(new) in b.locator('#note').inner_text()
        assert not list(new.iterdir())
        print('OK changed folder requires confirmation, no stale destination')
        a.locator('#download').click()
        assert 'startSelected' in flush()
        v=until('done')
        assert v['completed']==3 and Path(v['folder']).parent==new
        for path in (work/'media').iterdir():
            got=list(Path(v['folder']).glob('*'+path.suffix))
            assert len(got)==1 and got[0].read_bytes()==path.read_bytes(),path.suffix
            if path.name==first_video:
                assert got[0].name=="01 - "+first_video,got[0].name
        assert all(p.locator('#total').inner_text()=='已保存 3 项' for p in ui)
        assert not errors, errors
        print('OK local MP4 + MP3 + M4A, all 3 files byte-identical; frames',frames,'max bytes',maxBytes)
        # 第二轮保留第一项，加入一个新链接。跳过旧成品后，原始行号、技术参数和字节都需要保持正确。
        first_dir=Path(v['folder'])
        media=work/'media'
        (media/'fourth.mp4').write_bytes((media/first_video).read_bytes())
        a.locator('#again').click()
        assert 'reset' in flush()
        until('idle')
        a.locator('#settings').click()
        a.locator('#naming').fill('新批 - {集号} - {画质} - {编码}')
        a.locator('#back').click()
        a.locator('#links').fill(urls[0]+'\n'+site+'/fourth.mp4')
        flush()
        a.locator('#start').click()
        assert 'search' in flush()
        until('results')
        a.locator('#all').check()
        flush()
        for page in ui: page.wait_for_function("()=>sent.some(m=>m.action==='plan')")
        actions=flush()
        assert actions.count('plan')==2
        for i in range(2):
            preview=until('plan')['plan']
            assert preview['duplicates']==[1] and preview['outputFree']>0 and preview['tempFree']>0
        assert all('已保存 1 项' in page.locator('#planSummary').inner_text() for page in ui)
        a.locator('#download').click()
        assert 'startSelected' in flush()
        assert until('plan')['plan']['confirm']
        assert a.locator('#repeatDialog').is_visible() and not b.locator('#repeatDialog').is_visible()
        a.locator('#skipSaved').click()
        assert 'startSelected' in flush()
        v=until('done')
        out=Path(v['folder'])
        assert v['completed']==1 and len(list(out.iterdir()))==1 and len(list(first_dir.iterdir()))==3
        assert (out/'新批 - 2 - 160P - MPEG-4.mp4').read_bytes()==(media/'fourth.mp4').read_bytes()
        assert not errors,errors
        print('OK per-window preflight, duplicate confirmation, skipped previous, original index + probed resolution and codec; frames',frames,'max bytes',maxBytes)
    finally:
        proc.stdin.close()
        proc.wait(timeout=15)
        timer.cancel()
        ctx.browser.close()
    assert proc.returncode==0

def main():
    if not os.getenv("VB_BIN") or not os.getenv("YQ_TEST_BINARY"):
        raise SystemExit("请按 README.md 设置 VB_BIN 和 YQ_TEST_BINARY。")
    # 所有测试样本均现场合成。浏览器处于离线模式，只有测试下载器访问回环服务器。
    with tempfile.TemporaryDirectory(prefix="yq-flow-") as td:
        work=Path(td)
        folder=work/"media"
        folder.mkdir()
        ffmpeg=str(Path(os.environ['VB_BIN'])/"ffmpeg.exe")
        for file,codec in [(first_video,'aac'),('second.mp3','libmp3lame'),('third.m4a','aac')]:
            extra=['-f','lavfi','-i','color=c=black:s=240x160:d=2','-c:v','mpeg4'] if file.endswith('.mp4') else []
            subprocess.run([ffmpeg,'-nostdin','-v','error','-f','lavfi','-i','sine=duration=2:frequency=600',*extra,'-c:a',codec,str(folder/file)],check=True,creationflags=subprocess.CREATE_NO_WINDOW)
        with ThreadingHTTPServer(('127.0.0.1',0),partial(Handler,directory=str(folder))) as httpd:
            thread=Thread(target=httpd.serve_forever,daemon=True)
            thread.start()
            try:
                with sync_playwright() as pw:
                    run(pw,work,"http://127.0.0.1:"+str(httpd.server_port))
            finally:
                httpd.shutdown()
                thread.join()


if __name__ == "__main__":
    main()
