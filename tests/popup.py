"""弹窗和侧边栏的离线回归。只模拟浏览器端口，不访问外部网站、系统目录选择器或用户配置。"""
from pathlib import Path
import os
import argparse
from playwright.sync_api import sync_playwright

root = Path(__file__).resolve().parents[1]
page_url = (root / "extension" / "popup.html").as_uri()
init_js = r"""
(() => {
  const listeners = [];
  const host = {
     onMessage: {addListener: fn=>listeners.push(fn)},
     onDisconnect: {addListener(){}},
     postMessage: m=>window.sent.push(JSON.parse(JSON.stringify(m)))
  };
  window.sent=[];
  window.recv = x=>listeners.forEach(f=>f(x));
  const idle = {status:'idle',folder:'D:\\Demo',canChoose:true,canRefresh:true,canSearch:true,canBili:true,canDouyin:true};
  window.idle=idle;
  window.makeCatalog = (n, id, count=0) => {
     const items=Array.from({length:n},(_,i)=>({link:i+1,title:'第 '+(i+1)+' 集 · 本地演示视频和画质选择',duration:'23:30',status:'resolved',format:'MP4',preferred:1,
     options:[{ext:'MP4',width:1920,height:1080,bitrate:2650,size:482000000},{ext:'MP4',width:1280,height:720,bitrate:1640,size:284000000}]}));
     return {...idle,catalog:{id,round:2,revision:6,phase:'resolved',quality:'best',completed:n,total:n,items,choices:{},selected:items.slice(0,count).map(x=>x.link)}};
  };
  window.makeBatch = (status='downloading',n=50) => ({status,links:1000,completed:0,id:'demo',folder:'D:\\Demo',
   items:Array.from({length:n},(_,i)=>({link:i+1,title:'本地任务 '+(i+1),status:status==='paused'?'paused':i===0?status:'queued',size:300000,bytes:i===0?90000:0}))});
  window.chrome=window.chrome||{};
  Object.assign(window.chrome, {
      runtime:{connect(){return host;},getManifest:()=>({version:'test'})},
      tabs:{async getCurrent(){return undefined;},async query(){return [{url:'https://example.test/part.mp4'}];}},
      windows:{async getCurrent(){return {id:1};}},
      permissions:{async contains(){return false;},async request(){return false;},async remove(){return false;}}
  });
})();
"""

def run(browser, shots):
    ctx = browser.new_context(offline=True, viewport={'width': 480, 'height': 600})
    page = ctx.new_page()
    page.set_default_timeout(4000)
    errors = []
    page.on('pageerror', lambda error: errors.append(str(error)))
    page.add_init_script(init_js)
    failures = []

    def check(name, expr):
        if not page.evaluate(expr):
            failures.append(name)
        else:
            print('PASS', name)

    def capture(name):
        if shots:
            page.screenshot(path=shots / (name + '.png'), animations='disabled')

    for side in (False, True):
        page.goto(page_url + ('?panel=1' if side else ''))
        page.wait_for_load_state('load')
        check('中文链接、分享文案、逗号分隔与嵌套地址', """()=>{
          const a='https://example.test/片段（上）.mp4', b='https://example.test/片段（下）.mp4';
          const query='https://example.test/a.mp4?title=甲，乙&part=2';
          const nested='https://example.test/play?next=https://example.test/a.mp4';
          const ok=(input,expected)=>JSON.stringify(parse(input).urls)===JSON.stringify(expected.map(x=>new URL(x).href));
          return ok(a,[a]) && ok(query,[query]) && ok(nested,[nested]) &&
            ok(a+','+b,[a,b]) && ok(a+'，'+b,[a,b]) && ok('分享（'+a+'），请查收',[a]) &&
            ok('链接：【'+a+'】。',[a]) && ok('https://example.test/1.mp4。复制打开',[ 'https://example.test/1.mp4' ]) &&
            ok(a+' '+new URL(a).href,[a]) && ok('https://example.test/a,1.mp4',['https://example.test/a,1.mp4']);
        }""")
        check('深浅主题主按钮白字对比度', """async()=>{
          const html=document.documentElement, theme=html.dataset.theme;
          const button=document.querySelector('#start');
          const lum=s=>s.match(/[0-9]+/g).slice(0,3).map(n=>n/255).map(v=>v<=0.04045?v/12.92:((v+0.055)/1.055)**2.4)
            .reduce((sum,c,i)=>sum+c*[0.2126,0.7152,0.0722][i],0);
          let ok=true;
          for (const mode of ['light','dark']) {
            html.dataset.theme=mode;
            await new Promise(resolve=>setTimeout(resolve,300));
            const s=getComputedStyle(button), a=lum(s.color), b=lum(s.backgroundColor);
            ok=ok && (Math.max(a,b)+.05)/(Math.min(a,b)+.05)>=4.5;
          }
          if (theme) html.dataset.theme=theme; else delete html.dataset.theme;
          return ok;
        }""")
        check('bilibili 授权入口和首次检索提示', """()=>{
          recv(idle);
          const input=document.querySelector('#links');
          input.value='https://www.bilibili.com/bangumi/play/ep34489';
          input.dispatchEvent(new Event('input'));
          const hint=document.querySelector('#hint').textContent;
          input.value='';
          input.dispatchEvent(new Event('input'));
          return hint.includes('bilibili 登录状态') &&
            document.querySelector('#biliLogin').closest('label').textContent.includes('bilibili 登录状态');
        }""")
        check('混合链接一次识别两站，去重后只提交规范网址', """()=>{
          const dy='https://www.douyin.com/video/1234567890123456789';
          const bv='https://www.bilibili.com/video/BV1GJ411x7h7';
          const p=parse([dy+'?from=share',bv,dy,'https://example.test/a.mp4'].join(' '));
          const other=parse('https://example.test/?next='+bv);
          return p.bili && p.dy && !other.bili && !other.dy && p.urls.join()===[dy,bv,'https://example.test/a.mp4'].join();
        }""")
        check('模拟两站合并授权、单站撤销失败和拒绝，按浏览器回查结果恢复开关', """async()=>{
          const permissions=chrome.permissions;
          const granted=new Set(), calls=[];
          const bili=document.querySelector('#biliLogin'), dy=document.querySelector('#douyinAccess');
          const old=[bili.checked,dy.checked,prefs.biliGuest];
          try {
            chrome.permissions={
              async request(p){calls.push(p);for(const o of p.origins) granted.add(o);return true;},
              async remove(){throw Error('操作未完成');},
              async contains(p){return p.origins.every(o=>granted.has(o));}
            };
            const pending=setDouyinPermission(true,true);
            if(calls.length!==1 || !dy.disabled || !await pending || !bili.checked || !dy.checked || granted.size!==2) return false;
            await setBiliPermission(false);
            if(!bili.checked || bili.disabled || prefs.biliGuest || !dy.checked) return false;
            granted.clear();
            chrome.permissions.request=async()=>false;
            await setBiliPermission(true);
            return !bili.checked && !bili.disabled && prefs.biliGuest && !await setDouyinPermission(true) && !dy.disabled;
          } finally {
            chrome.permissions=permissions;
            [bili.checked,dy.checked]=old;
            saveOption('biliGuest',old[2]);
            note('');
          }
        }""")
        if side:
            page.set_viewport_size({'width':290,'height':620})
        check('bilibili 五种登录状态及窄栏换行', """()=>{
          const expected={guest:'bilibili 未登录',public:'bilibili 未授权',unknown:'bilibili 登录状态未确认',
            mismatch:'播放请求未识别到 bilibili 登录状态',login:'bilibili 已登录'};
          return Object.entries(expected).every(([access,caption])=>{
            const v=makeCatalog(23,access,23);
            v.catalog.items[0].biliAccess=access;
            recv(v);
            const summary=document.querySelector('#biliSummary');
            return !summary.hidden && summary.textContent.startsWith(caption) &&
              summary.scrollWidth<=summary.clientWidth+1;
          });
        }""")
        check('部分解析的混合画质提示与行顺序无关', """()=>{
          const render=access=>{
            const v=makeCatalog(3,access.join(),1);
            access.forEach((m,i)=>v.catalog.items[i].biliAccess=m);
            recv(v);
            const el=document.querySelector('#biliSummary');
            return el.scrollWidth<=el.clientWidth+1 ? el.textContent : '';
          };
          const a=render(['login','guest','public']), b=render(['guest','public','login']);
          return a===b && a.includes('已登录') && a.includes('游客画质') && a.includes('2 项') &&
            render(['login','mismatch']).includes('未识别');
        }""")
        if side:
            page.set_viewport_size({'width':480,'height':600})
        check('未更改画质时往返设置保留结果卡片内部节点', """()=>{
            recv(makeCatalog(3,'return',1));
            const first=document.querySelector('#videos .title').firstChild;
            document.querySelector('#settings').click();
            document.querySelector('#back').click();
            return first===document.querySelector('#videos .title').firstChild;
        }""")
        check('解析进度不改写勾选按钮，试看和登录提示按最新结果统计', """()=>{
            const v=makeCatalog(4,'delta',4);
            v.catalog.phase='resolving';
            v.catalog.items.forEach(x=>Object.assign(x,{status:'pending',resolving:true}));
            recv(v);
            const send=(link,status,access,phase='resolving')=>recv({status:'catalog',id:'delta',round:2,revision:7,
                completed:link,phase,items:[{link,status,title:'新标题 '+link,biliAccess:access}]});
            const observer=new MutationObserver(()=>{});
            observer.observe(document.querySelector('#resolve'),{attributes:true,childList:true,subtree:true});
            send(1,'resolved','login');
            const stable=!observer.takeRecords().length;
            observer.disconnect();
            send(2,'preview','public');
            send(3,'resolved','mismatch');
            const summary=document.querySelector('#biliSummary');
            if(!summary.textContent.includes('未识别') || document.querySelector('#selectedCount').textContent!=='3 / 3') return false;
            send(3,'resolved','guest');
            send(4,'error',null,'resolved');
            return stable && !summary.textContent.includes('未识别') && summary.textContent.includes('游客画质 2 项') &&
              summary.textContent.includes('1 项仅可试看') && document.querySelector('#resultCount').textContent.includes('1 个解析失败') &&
              document.querySelectorAll('#videos .pick:checked').length===3 && !document.querySelector('#download').disabled;
        }""")
        check('同一条回执交换两项试看状态时，分母不变也要同步已选数量', """()=>{
            const v=makeCatalog(4,'swap',3);
            v.catalog.phase='resolving';
            v.catalog.items[3].status='preview';
            recv(v);
            recv({status:'catalog',id:'swap',round:2,revision:7,completed:2,phase:'resolving',
              items:[{link:1,status:'preview'},{link:4,status:'resolved'}]});
            return document.querySelectorAll('#videos .pick:checked').length===2 &&
              document.querySelector('#selectedCount').textContent==='2 / 3' && document.querySelector('#all').indeterminate;
        }""")
        check('停留设置时接收勾选和解析，返回展示新选择与画质', """()=>{
            const v=makeCatalog(4,'background',1);
            v.catalog.phase='resolving';
            recv(v);
            document.querySelector('#settings').click();
            const emit=fields=>recv({id:'background',round:2,...fields});
            emit({status:'selection',revision:7,link:4,checked:true});
            emit({status:'format',revision:8,link:4,option:2});
            emit({status:'catalog',revision:9,completed:4,phase:'resolved',items:[{link:1,status:'preview',biliAccess:'guest'}]});
            if(document.querySelector('#choose').disabled) return false;
            document.querySelector('#back').click();
            const rows=document.querySelectorAll('#videos .item');
            return rows[0].querySelector('.pick').disabled && rows[3].querySelector('.pick').checked &&
              rows[3].querySelector('.qualityButton').textContent.includes('720p') &&
              document.querySelector('#selectedCount').textContent==='1 / 3';
        }""")
        page.evaluate('() => {recv(idle); recv(makeCatalog(1000,"catalog"))}')
        check('长列表推迟屏幕外布局且保留第 900 项的操作', """async()=>{
            const row=document.querySelector('#videos').children[899];
            if (getComputedStyle(row).contentVisibility!=='auto') return false;
            row.scrollIntoView({block:'center'});
            await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
            const before=row.getBoundingClientRect().top;
            row.querySelector('.qualityButton').click();
            const visible=!document.querySelector('#qualityMenu').hidden;
            document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape'}));
            document.querySelector('#settings').click();
            document.querySelector('#back').click();
            await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
            const delta=Math.abs(row.getBoundingClientRect().top-before);
            document.querySelector('main').scrollTop=0;
            return visible && delta<2;
        }""")
        page.locator('.pick').first.check()
        check('单行勾选不发送整表', """() => {
            const m=sent.at(-1);
            return m.action==='selection' && m.link===1 && m.checked && m.round===2 && !m.selected;
        }""")
        check('交叉回执与过期消息', """() => {
            const send=(revision,link,checked)=>recv({status:'selection',id:'catalog',round:2,revision,link,checked});
            send(7,1,true);send(8,1000,true);send(7,1000,false);
            return document.querySelectorAll('.pick:checked').length===2 && document.querySelector('#selectedCount').textContent==='2 / 1000';
        }""")
        check('画质更新和过期轮次', """() => {
            recv({status:'format',id:'catalog',link:1,round:2,revision:9,option:2});
            recv({status:'format',id:'catalog',link:1,round:1,revision:10,option:1});
            return !!document.querySelector('.qualityButton')?.textContent.includes('720p');
        }""")
        page.locator('#download').click()
        check('提交绑定当前勾选、画质轮次和保存位置', """() => {
            const m=sent.at(-1);
            return m.action==='startSelected' && m.revision===9 && m.round===2 && m.folder===idle.folder &&
              m.selected.join()==='1,1000' && m.formats[1]===2;
        }""")
        check('变更位置提示与勾选保留', """() => {
            recv({...makeCatalog(1000,'catalog',2),warning:'保存位置已变更，请确认后再次下载。'});
            const note=document.querySelector('#note');
            return note.getBoundingClientRect().top>=0 && note.getBoundingClientRect().bottom<innerHeight &&
              !note.hidden && !document.querySelector('#download').disabled && document.querySelectorAll('.pick:checked').length===2;
        }""")
        page.locator('#settings').click()
        check('打开设置触发位置同步', "()=>sent.at(-1).action==='refreshFolder'")
        page.locator('#back').click()
        # 新版支持选中解析、空间预检与下载确认，旧组件的固定用例仍使用上面的原始握手。
        check('升级文件后仍在运行旧后台时提示重新加载',"""()=>{
          recv({...makeCatalog(20,'review',2),canPlan:true});
          return !document.querySelector('#setup').hidden && document.querySelector('#reconnect').hidden &&
              document.querySelector('#instructions').textContent.includes('重新加载') &&
              document.querySelector('#reviewLine').hidden && document.querySelector('#compose').hidden;
        }""")
        page.evaluate("""() => {
          window.reviewDemo=()=>({...makeCatalog(20,'review',2),canPlan:true,planReady:true});
          recv(reviewDemo());
        }""")
        check('部分勾选时只解析选中项', """()=> {
          const button=document.querySelector('#resolve');
          if (!button.innerText.includes('解析选中') || !document.querySelector('#resolveAll')?.offsetWidth) return false;
          button.click(); const m=sent.at(-1);
          return m.action==='resolve' && m.selected.join()==='1,2' && m.round===2 && m.revision===6;
        }""")
        page.evaluate("()=>recv(reviewDemo())")
        check('保留一键解析全部', """()=> {
           const all=document.querySelector('#resolveAll');if(!all)return false;
           all.click();return sent.at(-1).action==='resolve' && !('selected' in sent.at(-1));
        }""")
        page.evaluate("()=>recv(reviewDemo())")
        page.locator('#settings').click()
        page.locator('#naming').fill('../{剧名}')
        check('阻止不安全的模板',"""()=>document.querySelector('#naming').getAttribute('aria-invalid')==='true'""")
        page.locator('#naming').fill('{剧名} - 第{集号}集 [{画质} {编码}]')
        check('命名模板即时预览',"""()=> document.querySelector('#namePreview').textContent.includes('1080P') &&
             JSON.parse(localStorage.getItem('preferences')).naming.includes('{集号}')""")
        page.locator('#naming').scroll_into_view_if_needed()
        check('输入模板时预览保持可见',"""()=>document.querySelector('#namePreview').getBoundingClientRect().bottom<=document.querySelector('main').getBoundingClientRect().bottom""")
        capture('naming'+('-side' if side else ''))
        page.locator('#back').click()
        page.wait_for_function("()=>sent.at(-1).action==='plan'")
        check('预检带上画质、当前目录和命名模板', """()=>{
          const m=sent.at(-1);window.request=m;
          return m.selected.join()==='1,2'&&m.formats[1]===1&&m.folder===idle.folder&&m.naming.includes('{剧名}');
        }""")
        check('过期预检不展示',"""()=>{
          window.planReply=(r,plan)=>recv({status:'plan',id:'review',round:2,revision:6,ticket:r.ticket,plan});
          window.budget={same:false,outputNeed:965000000,tempNeed:1930000000,outputFree:32*2**30,tempFree:9*2**30,
            tempFolder:'D:/YQ_Downloads/.temp',unknown:1,duplicates:[1],example:'星河 - 第3集 [1080P H.264]'};
          planReply({ticket:request.ticket-1},{...budget,block:'过期预检'});
          return !document.body.innerText.includes('过期预检');
        }""")
        page.evaluate("()=>planReply(request,budget)")
        capture('review'+('-side' if side else ''))
        page.locator('#planSummary').click()
        check('可检查成品盘和临时盘、未知大小和命名示例',"""()=>{
          const s=document.querySelector('#spaceDialog').innerText;
          return ['成品','临时','32 GB','9 GB','未知','第3集'].every(x=>s.includes(x));
        }""")
        capture('space'+('-side' if side else ''))
        page.keyboard.press('Escape')
        check('全部未知的预算不得显示零占用',"""()=>{
          planReply(request,{...budget,same:true,outputNeed:0,tempNeed:0,sharedNeed:0,unknown:2});
          return ['spaceTotal','outputSpace','tempSpace'].every(id=>{
            const line=document.getElementById(id).textContent;
            return line.includes('未知') && !line.includes('0 B');
          });
        }""")
        page.locator('#download').click()
        check('另一窗口改选后旧的重复下载确认失效',"""()=>{
          const before=sent.at(-1);
          planReply(before,{...budget,confirm:true});
          if (!document.querySelector('#repeatDialog').open) return false;
          recv({status:'selection',id:'review',round:2,revision:7,link:2,checked:false});
          planReply(before,{...budget,confirm:true});
          document.querySelector('#skipSaved').click();
          return !document.querySelector('#repeatDialog').open && sent.at(-1)===before;
        }""")
        page.evaluate('()=>recv(reviewDemo())')
        for button,choice in (('skipSaved','skip'),('downloadAgain','again')):
            page.locator('#download').click()
            page.evaluate("()=>planReply(sent.at(-1),{...budget,confirm:true})")
            check('只列出已保存项',"""()=>document.querySelector('#repeatDialog').open &&
                document.querySelector('#repeatList').children.length===1""")
            capture('duplicates'+('-side' if side else ''))
            page.locator('#'+button).click()
            check('重复选择生效 '+choice,"""()=>{const m=sent.at(-1);return m.action==='startSelected'&&
                m.repeat==='"""+choice+"""' && m.duplicates.join()==='1' && m.selected.join()==='1,2'}""")
            page.evaluate('()=>recv(reviewDemo())')
        if side:
            for width in (290,300,320,340,375,420):
                page.set_viewport_size({'width':width,'height':620})
                check('预检底栏宽度 '+str(width),"""()=>['footer','#selection','#reviewLine'].every(sel=>{
                  const el=document.querySelector(sel);return el.scrollWidth<=el.clientWidth+1;
                })""")
                if width==300: capture('review-300')
            page.set_viewport_size({'width':480,'height':600})
        page.locator('#settings').click()
        page.locator('#nameDefault').click()
        check('恢复默认命名',"""()=>!JSON.parse(localStorage.getItem('preferences')).naming""")
        page.locator('#back').click()
        check('下载、暂停和恢复显示同一中文标题', """() => {
            const title='1 星河初见 𠮷🌸';
            for (const status of ['downloading','paused','downloading']) {
                const v=makeBatch(status,1);
                v.links=1;v.paused=Number(status==='paused');
                Object.assign(v.items[0],{title,format:'MP4',duration:'24:09',bytes:3000});
                recv(v);
                const row=document.querySelector('#items .item');
                const label=row.querySelector('.title');
                if (label.textContent!==title || label.title!==title ||
                    !row.querySelector('.itemDetails').textContent.startsWith(title+' · ')) return false;
            }
            return true;
        }""")
        check('进度变化只更新活动卡片，保留标题、详情与待下载行', """()=>{
            recv(makeBatch());
            const row=document.querySelector('#items .item');
            const title=row.querySelector('.title').firstChild;
            row.querySelector('.itemDetails').hidden=false;
            const changes=new MutationObserver(()=>{});
            changes.observe(row.nextElementSibling,{attributes:true,childList:true,subtree:true,characterData:true});
            const next=makeBatch();
            Object.assign(next.items[0],{bytes:150000,speed:4096,eta:22});
            recv(next);
            const untouched=!changes.takeRecords().length;
            changes.disconnect();
            return untouched && row.querySelector('.title').firstChild===title &&
              row.querySelector('.track').getAttribute('aria-valuenow')==='50' &&
              row.querySelector('.rate').textContent==='4 KB/s' && !row.querySelector('.itemDetails').hidden &&
              row.querySelector('.itemDetails').textContent.includes('00:22');
        }""")
        check('未变的进度回执恢复按钮，取消确认与重试不沿用旧操作', """()=>{
            const row=document.querySelector('#items .item'),button=row.querySelector('.itemToggle');
            button.click();
            if(!button.disabled || sent.at(-1).action!=='pauseItem') return false;
            recv({status:'note',message:'操作过于频繁'});
            if(button.disabled) return false;
            document.querySelector('#cancel').click();
            if(!button.disabled) return false;
            document.querySelector('#keep').click();
            if(button.disabled) return false;
            const v=makeBatch('paused');
            Object.assign(v.items[0],{status:'failed',title:'新标题',message:'本次失败',duration:'125',format:'WEBM'});
            recv(v);
            button.click();
            return row.querySelector('.title').textContent==='新标题' && row.querySelector('.duration').textContent==='02:05' &&
              row.querySelector('.format').textContent==='WEBM' && row.querySelector('.itemIssue').textContent==='本次失败' &&
              sent.at(-1).action==='resumeItem' && sent.at(-1).link===1;
        }""")
        check('完成列表追加不重建旧行，同数量替换、清空和重连也能同步', """()=>{
            const list=document.querySelector('#finishedRows');
            const finish=(...finished)=>recv({...makeBatch('downloading',0),finished,completed:finished.length});
            const a={link:2,title:'第二集'},b={link:5,title:'第五集'};
            finish(a);
            const first=list.firstChild;
            finish({...a},b);
            if(list.firstChild!==first || list.lastChild.textContent!=='第五集') return false;
            finish({link:1},a);
            if(list.firstChild.textContent!=='视频 1' || list.lastChild.title!=='第二集') return false;
            finish();
            if(list.childElementCount || !document.querySelector('#finishedList').hidden) return false;
            finish(b);
            return list.childElementCount===1 && list.firstChild.title==='第五集';
        }""")
        check('下载转合并保留滚动', """() => {
            const main=document.querySelector('main');
            recv(makeBatch());main.scrollTop=2150;
            const start=main.scrollTop;
            recv(makeBatch('merging'));
            return start>0 && main.scrollTop===start;
        }""")
        check('上方卡片完成后仍在查看同一项', """() => {
            const main=document.querySelector('main');
            const v=makeBatch('merging');
            const top=()=>document.querySelector('#items [data-link="21"]').getBoundingClientRect().top;
            main.scrollTop=2190;
            const start=top();
            v.items.shift();v.completed=1;recv(v);
            return Math.abs(start-top())<2;
        }""")
        page.evaluate("""() => {
            const v = makeBatch('paused');
            Object.assign(v,{status:'failed',failed:1,paused:999,page:1,pages:20,pageSize:50,waiting:1000});
            Object.assign(v.items[1],{status:'failed',message:'没有符合所选画质的视频格式。'});
            window.mixed=v;
            recv(v);
            document.querySelector('main').scrollTop=0;
        }""")
        check('混合队列摘要、详情和失败原因', """() => {
            const row=document.querySelectorAll('#items .item')[1];
            const info=document.getElementById('batchSummary').textContent;
            return info.includes('1 项失败') && info.includes('999 项已暂停') &&
              row.innerText.includes('所选画质') && row.querySelector('.itemDetails').textContent.includes('所选画质');
        }""")
        check('可以跳转到第 20 页', """() => {
           const selector=document.getElementById('queuePage');
           if(!selector || selector.options.length!==20 || selector.closest('nav').hidden)return false;
           selector.value='20';selector.dispatchEvent(new Event('change'));
           const m=sent.at(-1);
           return m.action==='page' && m.page===20 && m.id==='demo';
        }""")
        page.evaluate("()=>recv({...mixed})")
        check('仅重试失败和全部继续是两种操作', """() => {
            const retry=document.querySelector('#retryFailed'), all=document.querySelector('#resumeAll');
            if (!retry?.offsetWidth || !all?.offsetWidth) return false;
            retry.click();all.click();
            return sent.at(-2)?.action==='retryFailed' && sent.at(-1)?.action==='resumeAll';
        }""")
        if side:
            for width in (290, 300, 320, 340, 375, 420):
                page.set_viewport_size({'width': width, 'height': 720})
                check('侧栏宽度 ' + str(width), """()=>['header','footer','main','#batchSummary','#items'].every(selector=>{
                   const el=document.querySelector(selector);
                   return el.scrollWidth<=el.clientWidth+1;
                })""")
                if width in (300, 375):
                    capture('panel-'+str(width))
        else:
            capture('popup')
            page.evaluate("()=>document.documentElement.dataset.theme='light'")
            capture('light')
        check('翻页只对当前编号发出操作', """() => {
           const v={...mixed,page:20,items:mixed.items.map((item,n)=>({...item,link:n+951,title:'任务 '+(n+951)}))};
           recv(v);
           const last=document.querySelector('#items .item:last-child');
           last.querySelector('.itemToggle').click();
           return sent.at(-1).link===1000 && sent.at(-1).action==='resumeItem' && document.querySelector('main').scrollTop===0;
        }""")
    ctx.close()
    assert not errors and not failures, (errors, failures)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--screenshots', type=Path, help='可选的全新截图目录')
    parser.add_argument('--chrome', default=os.getenv('YQ_REVIEW_CHROME'), help='可选的 Chromium 可执行文件')
    args = parser.parse_args()
    if args.screenshots:
        args.screenshots.mkdir()
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=args.chrome, headless=True)
        try:
            run(browser, args.screenshots)
        finally:
            browser.close()
