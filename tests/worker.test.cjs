'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const source = fs.readFileSync(require.resolve('../extension/worker.js'), 'utf8');

// 用可主动触发的事件模拟浏览器回调，测试可以控制消息和断开事件的先后顺序。
function event() {
  const listeners = [];
  return {addListener: fn => listeners.push(fn), fire: value => listeners.forEach(f=>f(value))};
}
// 每个模拟端口有独立发件记录，方便断言敏感字段到底传给了哪一方。
function port() {
  const messages = [];
  return {messages, onMessage:event(), onDisconnect:event(), postMessage(m){messages.push(m);},
    disconnect(){this.onDisconnect.fire();}};
}
// 在隔离的脚本上下文中加载真实后台代码。以测试替身接管浏览器、本地端口和网络调用。
function start(browser={}) {
  const host=port(), hosts=[], onConnect=event(), popups=[], names=[];
  const runtime={id:'test', getURL:p=>'chrome-extension://test/'+p, onConnect,
    connectNative(name){names.push(name);hosts.push(hosts.length?port():host);return hosts.at(-1);}};
  const action={setBadgeText(){},setBadgeBackgroundColor(){},setTitle(){},
    async openPopup(options){popups.push(options);},...browser.action};
  const extension={inIncognitoContext:!!browser.incognito};
  const context=vm.createContext({chrome:{runtime,action,extension,permissions:browser.permissions,notifications:browser.notifications,
    tabs:browser.tabs,scripting:browser.scripting},
    indexedDB:browser.indexedDB,crypto:require('node:crypto').webcrypto,
    fetch:browser.fetch,URL,AbortSignal,AbortController,TextEncoder,TextDecoder,
    setTimeout: browser.setTimeout ?? ((fn,ms)=>setTimeout(fn,ms).unref()),clearTimeout});
  context.importScripts=(path)=>vm.runInContext(fs.readFileSync(require.resolve('../extension/'+path),'utf8'),context);
  vm.runInNewContext(source,context);
  function connect(panel=false,sender={}) {
    const client=port();
    client.name='popup';
    client.sender={id:'test',url:runtime.getURL('popup.html'+(panel?'?panel=1':'')),...sender};
    onConnect.fire(client);
    return client;
  }
  const idle={status:'idle',folder:'D:\\YQ_Downloads',canChoose:true,canSearch:true};
  return {connect,host,hosts,idle,popups,names};
}
const nextTick=()=>new Promise(resolve=>setImmediate(resolve));

test('完成通知与扩展共用 128 像素图标',async()=>{
  const notices=[];
  const {connect,host}=start({
    permissions:{async contains({permissions}){return permissions?.includes('notifications');}},
    notifications:{async create(options){notices.push(options);}}
  });
  connect();
  host.onMessage.fire({status:'done',completed:1,notify:true});
  await nextTick();
  assert.equal(notices.length,1);
  assert.equal(notices[0].iconUrl,require('../extension/manifest.json').icons['128']);
});

test('批量进度保留逐帧数据，但相同徽标只写一次，单项进度和暂停仍更新',()=>{
  const badges=[],colors=[],titles=[];
  const {connect,host}=start({action:{setBadgeText:({text})=>badges.push(text),
    setBadgeBackgroundColor:({color})=>colors.push(color),setTitle:({title})=>titles.push(title)}});
  const ui=connect();
  for (let bytes=1;bytes<=20;bytes++) host.onMessage.fire({status:'downloading',links:50,size:100,bytes});
  assert.equal(ui.messages.length,20);
  assert.equal(ui.messages.at(-1).bytes,20);
  assert.deepEqual(badges,['↓']);
  assert.equal(colors.length,1);
  assert.equal(titles.length,1);
  for (const bytes of [201,209,210,1000]) host.onMessage.fire({status:'downloading',links:1,size:1000,bytes});
  host.onMessage.fire({status:'paused'});
  host.onMessage.fire({status:'downloading',links:50});
  host.onMessage.fire({status:'idle'});
  assert.deepEqual(badges,['↓','20%','21%','99%','Ⅱ','↓','']);
  assert.equal(titles.at(-1),'YQ视频下载器');
});
const play={status:'bili',id:'1',bili:{ep:34489,download:true}};
const video={id:80,width:1920,height:1080,bandwidth:2600000,codecid:7,codecs:'avc1',base_url:'https://a.bilivideo.com/test.m4s'};
// 模拟账号接口与播放接口分别返回结果，故意在账号响应加入额外字段，以便发现不必要的数据转发。
function browserSession(result,allowed=true) {
  const calls=[];
  const app=start({
    permissions:{async contains({origins}){return allowed && origins?.join()==='https://api.bilibili.com/*';}},
    async fetch(url,options){
      calls.push({url:String(url),options});
      const json=String(url).endsWith('/nav')?{code:0,data:{isLogin:true,uname:'private'}}:result;
      return new Response(JSON.stringify(json));
    }
  });
  const ui=app.connect();
  app.host.onMessage.fire(app.idle);
  return {...app,ui,calls};
}
// 授权后的请求由后台发送，界面不能收到账号资料或可直接播放的媒体地址。
test('only a native play request uses this browser session, no profile data or playback links reach the popup',async()=>{
  const {host,ui,calls}=browserSession({code:0,result:{play_check:{play_detail:'PLAY_WHOLE'},
    video_info:{timelength:125000,dash:{video:[{...video,extra:'private'}]}},private:'private'}});
  host.onMessage.fire(play);
  await nextTick();
  const reply=host.messages.at(-1);
  assert.equal(reply?.action,'biliResult');
  assert.equal(reply.id,'1');
  assert.equal(reply.bili.access,'login');
  assert.equal(reply.bili.info.dash.video[0].base_url,video.base_url);
  assert.ok(calls.some(({url})=>url.includes('/pgc/player/web/v2/playurl?') && new URL(url).searchParams.get('ep_id')==='34489'));
  for(const {url,options} of calls) {
    assert.equal(new URL(url).origin,'https://api.bilibili.com');
    assert.equal(options.credentials,'include');
    assert.equal(options.redirect,'error');
    assert.equal(options.cache,'no-store');
  }
  assert.doesNotMatch(JSON.stringify(reply),/private/);
  assert.deepEqual(ui.messages.map(m=>m.status),['idle']);
  ui.onMessage.fire({action:'biliResult',bili:{},id:'1'});
  assert.equal(host.messages.length,1);
});
// 即便试看响应携带可播放的低清地址，也只能报告试看状态。
test('preview yields no stream, even if there is a playable 480p URL',async()=>{
  for (const status of [{play_check:{play_detail:'PLAY_PREVIEW'}},{play_video_type:'preview'}]) {
    const {host}=browserSession({code:0,result:{...status,video_info:{quality:32,durl:[{url:video.base_url,length:360193}],timelength:1449661}}});
    host.onMessage.fire(play);
    await nextTick();
    const reply=host.messages.at(-1);
    assert.equal(reply?.bili.preview,true);
    assert.doesNotMatch(JSON.stringify(reply),/bilivideo/);
  }
});
// 拒绝授权时不发网络请求，伪造的标识也不能把请求改发到其他地址。
test('permission denial makes no browser request and an invalid video ID cannot change the destination',async()=>{
  for(const [allowed,bili] of [[false,play.bili],[true,{bvid:'BV1/../attack',cid:37}],[true,{ep:'1&x=y'}]]) {
    const {host,calls}=browserSession({},allowed);
    host.onMessage.fire({...play,bili});
    await nextTick();
    assert.equal(calls.length,0);
    assert.equal(host.messages.at(-1)?.bili.access,allowed?'invalid':'public');
  }
});
// 普通投稿只展示实际可用的媒体轨道，不把站点宣传的更高画质当作下载选项。
test('regular BV resolution transmits only real formats, never URLs or unavailable qualities',async()=>{
  const {host,calls}=browserSession({code:0,data:{accept_quality:[120,80],dash:{video:[video]}}});
  host.onMessage.fire({...play,bili:{bvid:'BV1GJ411x7h7',cid:137649199}});
  await nextTick();
  const reply=host.messages.at(-1);
  assert.equal(reply?.bili.info.dash.video.length,1);
  assert.equal(reply.bili.info.dash.video[0].height,1080);
  assert.doesNotMatch(JSON.stringify(reply),/bilivideo|accept_quality/);
  assert.ok(calls.some(({url})=>url.includes('bvid=BV1GJ411x7h7') && url.includes('cid=137649199')));
});
// 本地端口使用的名称必须与安装器注册的名称相同。
test('the browser connects to the registered YQ host',()=>{
  const app=start();
  app.connect();
  assert.deepEqual(app.names,['io.yq.video_batch']);
});

test('来源不符或来源不透明的界面无法触发本地连接',()=>{
  const app=start();
  for(const sender of [{origin:'null'},{origin:'https://example.test'},{id:'other'},{url:'chrome-extension://test/popup.html?bad=1'}]){
    app.connect(false,sender);
  }
  assert.equal(app.hosts.length,0);
  app.connect(true,{origin:'chrome-extension://test'});
  assert.equal(app.hosts.length,1);
});

test('bilibili 非布尔下载标志不能取出临时链接',async()=>{
  const {host}=browserSession({code:0,result:{video_info:{dash:{video:[video]}}}});
  host.onMessage.fire({...play,bili:{ep:34489,download:'false'}});
  await nextTick();
  assert.equal(host.messages.length,1);
  assert.equal(JSON.stringify(host.messages).includes('bilivideo'),false);
});

test('bilibili 畸形字段不能进入有类型的本地消息，下一次查询仍有效',async()=>{
  const bad={private:'unexpected'};
  for (const video_info of [{timelength:bad},{quality:'80'},{dash:{video:[{...video,codecs:bad}]}},
    {dash:{audio:[{...video,size:1.5}]}},{durl:[{length:bad,url:video.base_url}]}]) {
    const result={code:0,result:{video_info}};
    const {host}=browserSession(result);
    host.onMessage.fire(play);
    await nextTick();
    assert.equal(host.messages[0]?.bili.access,'error');
    assert.equal(JSON.stringify(host.messages).includes('unexpected'),false);
    result.result.video_info={dash:{video:[video]}};
    host.onMessage.fire({...play,id:'2'});
    await nextTick();
    assert.equal(host.messages[1]?.bili.info?.dash.video[0].height,1080);
  }
});

test('bilibili 接口的实际响应体超限时终止，仅返回固定错误',async()=>{
  const {host}=browserSession({code:0,result:{video_info:{dash:{video:[video]}}},padding:' '.repeat(8*1024*1024)});
  host.onMessage.fire(play);
  await nextTick();
  assert.equal(host.messages[0]?.bili.access,'error');
  assert.equal(host.messages[0]?.bili.info,undefined);
});

test('单段媒体的保护标志与不合规地址不能被转交',async()=>{
  for (const f of [{url:video.base_url,is_drm:1},{url:video.base_url,content_protection:{}},
    {url:'https://a.bilivideo.com/a\nb'},{url:'https://a.bilivideo.com/'},
    {url:'https://a.bilivideo.com/clip#meta'},{url:'https://a.bilivideo.com/clip\\extra'}]) {
    const {host}=browserSession({code:0,result:{video_info:{quality:80,durl:[f]}}});
    host.onMessage.fire(play);
    await nextTick();
    assert.equal(host.messages.length,1);
    assert.equal(JSON.stringify(host.messages).includes('bilivideo'),false);
  }
});

test('请求期间撤销站点授权后不再把播放信息送交本地组件',async()=>{
  let allowed=true;
  const app=start({permissions:{contains:async()=>allowed},fetch:async()=>{
    allowed=false;
    return new Response(JSON.stringify({code:0,result:{play_view_business_info:{user_status:{is_login:1}},video_info:{dash:{video:[video]}}}}));
  }});
  app.connect();
  app.host.onMessage.fire(play);
  await nextTick();
  assert.equal(app.host.messages[0]?.bili.access,'error');
  assert.equal(app.host.messages[0]?.bili.info,undefined);
});

test('站点授权被撤销后，试看和不可用分支也不透露登录状态',async()=>{
  for (const extra of [{play_video_type:'preview'},{play_video_type:'none'},{video_info:{is_drm:1}}]) {
    let allowed=true;
    const result={play_view_business_info:{user_status:{is_login:1}},...extra};
    const app=start({permissions:{contains:async()=>allowed},fetch:async()=>{
      allowed=false;
      return new Response(JSON.stringify({code:0,result}));
    }});
    app.connect();
    app.host.onMessage.fire(play);
    await nextTick();
    assert.deepEqual({...app.host.messages[0]?.bili},{access:'error'});
  }
});

test('无效的播放请求不会发起网络访问或中断后续查询',async()=>{
  const {host,calls}=browserSession({code:0,result:{video_info:{dash:{video:[video]}}}});
  host.onMessage.fire({...play,bili:null});
  await nextTick();
  assert.equal(host.messages[0]?.bili.access,'invalid');
  assert.equal(calls.length,0);
  host.onMessage.fire({...play,id:'2'});
  await nextTick();
  assert.equal(host.messages[1]?.bili.info.dash.video.length,1);
});
const profileRequest={status:'blocked',needsProfile:true,message:'请更新扩展'};
// Node 没有 IndexedDB。每份替身代表一个浏览器配置，写入只有在事务提交后才能读到。
function profileDB() {
  const data=new Map();
  let store;
  return {
    open(){
      const open={result:{
        createObjectStore(name){store=name;},
        close(){},
        transaction:(name,mode)=>{
          if(name!==store || mode!=='readwrite') throw Error('invalid transaction');
          let aborted=false,write;
          const tx={abort(){aborted=true;},objectStore:()=>({
            add(value,key){if(data.has(key)) aborted=true;else write=[key,value];},
            get:key=>{
              const read={};
              queueMicrotask(()=>{
                read.result=this.invalid?'bad id':data.get(key);
                read.onsuccess();
                const finish=()=>{
                  if(aborted || this.fail) return tx.onabort();
                  if(write) data.set(...write);
                  tx.oncomplete();
                };
                if(this.wait) this.finish=finish;
                else queueMicrotask(finish);
              });
              return read;
            }
          })};
          return tx;
        }
      }};
      queueMicrotask(()=>{
        if(this.blocked) return open.onblocked();
        if(!store) open.onupgradeneeded();
        open.onsuccess();
      });
      return open;
    }
  };
}
test('浏览器标识只回传给请求它的宿主，重启保留，普通、无痕和不同配置互相隔离',async()=>{
  async function identify(indexedDB,incognito=false){
    const {connect,host,idle}=start({indexedDB,incognito}),ui=connect();
    ui.onMessage.fire({action:'profile',id:'a'.repeat(32)});
    assert.deepEqual(host.messages,[]);
    host.onMessage.fire(profileRequest);
    host.onMessage.fire(profileRequest);
    ui.onMessage.fire({action:'open'});
    ui.onMessage.fire({action:'resume',id:'old'});
    await nextTick();
    assert.deepEqual(ui.messages,[]);
    assert.equal(host.messages.length,1);
    const reply=host.messages[0];
    assert.match(reply.id,/^[0-9a-f]{32}$/);
    assert.deepEqual({...reply},{action:'profile',id:reply.id,...(incognito?{incognito:true}:{})});
    host.onMessage.fire(idle);
    assert.deepEqual(ui.messages.map(m=>m.status),['idle']);
    assert.ok(!JSON.stringify(ui.messages).includes(reply.id));
    return reply.id;
  }
  const db=profileDB(),id=await identify(db);
  assert.equal(await identify(db),id);
  assert.notEqual(await identify(db,true),id);
  assert.notEqual(await identify(profileDB()),id);
});
test('旧组件直接返回状态时无需标识，普通阻塞提示照常显示',async()=>{
  for (const first of [{status:'idle'},{status:'blocked',message:'组件忙'}]) {
    const {connect,host}=start({indexedDB:profileDB()}),ui=connect();
    host.onMessage.fire(first);
    host.onMessage.fire(profileRequest);
    await nextTick();
    assert.deepEqual(host.messages,[]);
    assert.deepEqual(ui.messages.map(m=>m.status),[first.status]);
    assert.equal(ui.messages[0].message,first.message);
  }
});
test('标识数据损坏、存储阻塞或提交失败时释放连接，可重试且不借用其他队列',async()=>{
  for (const field of ['invalid','blocked','fail']) {
    const db=profileDB();
    db[field]=true;
    const {connect,host,hosts}=start({indexedDB:db}),ui=connect();
    let closed=false;
    host.onDisconnect.addListener(()=>{closed=true;});
    host.onMessage.fire(profileRequest);
    await nextTick();
    assert.equal(closed,true);
    assert.deepEqual(host.messages,[]);
    assert.equal(ui.messages.at(-1)?.status,'blocked');
    assert.match(ui.messages.at(-1).message,/重新连接/);
    db[field]=false;
    ui.onMessage.fire({action:'reconnect'});
    hosts[1].onMessage.fire(profileRequest);
    await nextTick();
    assert.equal(hosts[1].messages[0]?.action,'profile');
  }
});
test('提交前不向宿主发送标识，过期的事务不能响应旧端口或中断新连接',async()=>{
  for(const fail of [false,true]) {
    const db=profileDB();
    db.wait=true;
    const {connect,host,hosts,idle}=start({indexedDB:db}),ui=connect();
    host.onMessage.fire(profileRequest);
    await nextTick();
    assert.deepEqual(host.messages,[]);
    host.disconnect();
    ui.onMessage.fire({action:'reconnect'});
    hosts[1].onMessage.fire(idle);
    db.fail=fail;
    assert.equal(typeof db.finish,'function');
    db.finish();
    await nextTick();
    assert.deepEqual(host.messages,[]);
    assert.equal(ui.messages.at(-1).status,'idle');
    ui.onMessage.fire({action:'open'});
    assert.deepEqual(hosts[1].messages.map(m=>m.action),['open']);
  }
});
// 打开目录触发弹窗收起时，宿主仍须有时间等待窗口注册。普通关闭继续快速释放连接。
test('opening a folder keeps the host alive through Explorer startup without retaining an idle connection',()=>{
  for (const opening of [false,true]) {
    const timers=[];
    const {connect,host,idle}=start({setTimeout(fn,ms){timers.push({fn,ms});}});
    const ui=connect();
    host.onMessage.fire(idle);
    if(opening) ui.onMessage.fire({action:'open'});
    ui.disconnect();
    const last=timers.at(-1);
    if(opening){
      assert.equal(host.messages.at(-1).action,'open');
      assert.ok(last.ms>=2000 && last.ms<=3000);
    }else assert.equal(last.ms,350);
    let closed=false;
    host.onDisconnect.addListener(()=>{closed=true;});
    last.fn();
    assert.equal(closed,true);
  }
});
// 选择和取消都可能使弹窗失焦。不能强制重新弹窗，用户主动打开时需要找回原草稿。
for(const cancel of [false,true]) test('no popup after folder '+(cancel?'cancel':'selection')+', preserve the draft',()=>{
  const {connect,host,idle,popups}=start();
  const ui=connect();
  host.onMessage.fire(idle);
  ui.onMessage.fire({action:'choose',draft:'https://example.org/a',restoreSettings:true});
  ui.onMessage.fire({action:'choose'});
  assert.deepEqual(host.messages.map(m=>m.action),['choose']);
  ui.disconnect();
  const folder=cancel?idle.folder:'E:\\My Video';
  host.onMessage.fire({...idle,folder});
  assert.equal(popups.length,0);
  const reopened=connect().messages.at(-1);
  assert.equal(reopened.folder,folder);
  assert.equal(reopened.draft,'https://example.org/a');
  assert.equal(reopened.restoreSettings,true);
});
// 侧边栏可直接收到目录变更。主动返回弹窗时等侧边栏断开，避免焦点竞争。
test('side panel gets new folder directly and explicit switch to popup still works',()=>{
  const {connect,host,idle,popups}=start();
  const ui=connect(true);
  host.onMessage.fire(idle);
  ui.onMessage.fire({action:'surfaceReady',windowId:31});
  ui.onMessage.fire({action:'choose'});
  host.onMessage.fire({...idle,folder:'E:\\Example'});
  assert.equal(ui.messages.at(-1).folder,'E:\\Example');
  assert.equal(popups.length,0);
  ui.onMessage.fire({action:'openPopup'});
  ui.disconnect();
  assert.equal(popups.length,1);
  assert.equal(popups[0].windowId,31);
});

// 分块传入整季列表时仅在最后应用单集预选，随后手动改选和切换界面都应保留选择。
test('episode picks are applied once across chunks and survive popup and side panel switches',()=>{
  const {connect,host,idle}=start(),ui=connect();
  host.onMessage.fire(idle);
  const send=(phase,items=[])=>host.onMessage.fire({status:'catalog',id:'season',phase,items});
  const rows=Array.from({length:26},(_,i)=>({link:i+1,preselected:i===11 || i===24}));
  send('searching');
  send('searching',rows.slice(0,24));
  send('searching',rows.slice(24));
  send('results');
  const catalog=ui.messages.at(-1).catalog;
  assert.equal(catalog.items.length,26);
  assert.deepEqual([...catalog.selected],[12,25]);
  const panel=connect(true);
  assert.deepEqual([...panel.messages.at(-1).catalog.selected],[12,25]);
  panel.onMessage.fire({action:'selection',id:'season',selected:[7]});
  assert.deepEqual([...ui.messages.at(-1).catalog.selected],[7]);
  send('resolving');
  send('results');
  assert.deepEqual([...ui.messages.at(-1).catalog.selected],[7]);
  ui.onMessage.fire({action:'selection',id:'season',selected:[]});
  send('resolving');
  send('resolved',[{link:12,status:'resolved'}]);
  assert.deepEqual([...connect().messages.at(-1).catalog.selected],[]);
  send('closed');
  host.onMessage.fire({status:'catalog',id:'next',phase:'results',items:[{link:1}]});
  assert.deepEqual([...ui.messages.at(-1).catalog.selected],[]);
});
// 单集预选不能高于观看权限。识别为试看后自动取消勾选。
test('a preselected episode is removed if it turns out to be preview only',()=>{
  const {connect,host,idle}=start(),ui=connect();
  host.onMessage.fire(idle);
  const frame={status:'catalog',id:'episodes'};
  host.onMessage.fire({...frame,phase:'results',items:[{link:1},{link:2,preselected:true},{link:3,preselected:true,status:'preview'}]});
  assert.deepEqual([...ui.messages.at(-1).catalog.selected],[2]);
  host.onMessage.fire({...frame,phase:'resolving'});
  host.onMessage.fire({...frame,phase:'resolved',items:[{link:2,status:'preview'}]});
  const panel=connect(true);
  assert.deepEqual([...panel.messages.at(-1).catalog.selected],[]);
  panel.onMessage.fire({action:'startSelected',id:'episodes',selected:[2]});
  assert.equal(host.messages.some(m=>m.action==='startSelected'),false);
});
// 验证全选、重新打开和直接提交三个入口都能排除已知的试看项。
test('select all cannot send known preview items to the downloader or retain them after reopening',()=>{
  const {connect,host,idle}=start(),ui=connect();
  host.onMessage.fire(idle);
  const frame={status:'catalog',id:'batch',phase:'results',items:[{link:1,title:'full'},{link:2,title:'preview'}]};
  host.onMessage.fire(frame);
  ui.onMessage.fire({action:'selection',id:'batch',selected:[1,2]});
  host.onMessage.fire({...frame,phase:'resolving',items:[]});
  host.onMessage.fire({...frame,phase:'resolved',items:[{link:2,status:'preview',message:'仅可试看'}]});
  const again=connect(true);
  assert.deepEqual([...again.messages.at(-1).catalog.selected],[1]);
  again.onMessage.fire({action:'selection',id:'batch',selected:[1,2]});
  assert.deepEqual([...ui.messages.at(-1).catalog.selected],[1]);
  ui.onMessage.fire({action:'startSelected',id:'batch',selected:[2]});
  assert.equal(host.messages.some(m=>m.action==='startSelected'),false);
});
// 跳过提前解析时，正式下载与续传仍需声明支持浏览器会话查询。
test('native download and resume commands enable authenticated queries even when no resolve was requested',()=>{
  const {host,connect,idle}=start(),ui=connect();
  host.onMessage.fire({...idle,canBili:true});
  ui.onMessage.fire({action:'search',urls:['https://www.bilibili.com/bangumi/play/ss1177']});
  host.onMessage.fire({status:'catalog',id:'batch',phase:'results',items:[{link:1}]});
  ui.onMessage.fire({action:'startSelected',id:'batch',selected:[1]});
  host.onMessage.fire({status:'paused',id:'task'});
  ui.onMessage.fire({action:'resume',id:'task'});
  assert.deepEqual(host.messages.map(m=>m.biliClient),[true,true,true]);
  assert.deepEqual(host.messages.map(m=>m.douyinClient),[true,true,true]);
});
// 已有授权但网络失败时报告访问错误，避免误导用户重新授权或泄露响应细节。
test('a failed authorized request cannot be reported as permission denial or include private data',async()=>{
  const failed=start({permissions:{contains:async()=>true},fetch:async()=>{throw Error('private account data');}});
  failed.connect();
  failed.host.onMessage.fire(play);
  await nextTick();
  assert.equal(failed.host.messages.at(-1).bili.access,'error');
  assert.doesNotMatch(JSON.stringify(failed.host.messages),/private/);
  const app=browserSession({code:-10403});
  app.host.onMessage.fire(play);
  await nextTick();
  assert.equal(app.host.messages.at(-1).bili.unavailable,true);
});

// 账号状态和播放权限可能冲突，播放接口明确按游客处理时优先报告不一致。
test('a rejected playback session must not masquerade as the logged-in account',async()=>{
  const {host}=browserSession({code:0,result:{play_check:{play_detail:'PLAY_WHOLE'},
    play_view_business_info:{user_status:{is_login:0}},
    video_info:{dash:{video:[video]}}}});
  host.onMessage.fire(play);
  await nextTick();
  const reply=host.messages.at(-1);
  assert.equal(reply.bili.access,'mismatch');
  assert.doesNotMatch(JSON.stringify(reply),/bilivideo/);
});
// 核验不可播放、受保护和长度不足三类响应，确保不会回传可误作正片的地址。
test('closed or invalid streams never leave the extension, including protected and partial video',async()=>{
  for(const [status,video_info] of [
    ['protected',{is_drm:1,dash:{video:[video]}}],
    ['preview',{timelength:1449661,durl:[{length:360193,url:video.base_url}]}],
    ['preview',{is_preview:true,dash:{video:[video]}}]]){
    const {host}=browserSession({code:0,result:{video_info}});
    host.onMessage.fire(play);
    await nextTick();
    const reply=host.messages.at(-1);
    assert.equal(reply.bili[status],true);
    assert.doesNotMatch(JSON.stringify(reply),/bilivideo/);
  }
});
// 主地址不可用时只接受受信任域内的 HTTPS 备用链接。
test('skip foreign and insecure hosts; accept a secure bilibili media backup',async()=>{
  const video1={...video,base_url:'http://a.bilivideo.com/source',backup_url:[video.base_url]};
  const video2={...video,base_url:'https://a.bilivideo.com.unrelated.test/file'};
  const video3={...video,base_url:'https://unrelated.test@a.bilivideo.com/file'};
  const {host}=browserSession({code:0,result:{video_info:{dash:{video:[video1,video2,video3]}}}});
  host.onMessage.fire(play);
  await nextTick();
  const rows=host.messages.at(-1).bili.info.dash.video;
  assert.equal(rows.length,1);
  assert.equal(rows[0].base_url,video.base_url);
});

// 同时核对站点授权范围、发起方、请求类型、方法和两个播放路径，防止规则影响普通网页。
test('bilibili origin and playback referrer rules are limited to this extension’s GETs',()=>{
  const manifest=JSON.parse(fs.readFileSync(require.resolve('../extension/manifest.json'),'utf8'));
  assert.deepEqual(manifest.optional_host_permissions,['https://api.bilibili.com/*','https://www.douyin.com/*']);
  assert.ok(manifest.optional_permissions.includes('scripting'));
  assert.ok(!manifest.permissions.some(p=>['tabs','scripting','debugger','webRequest'].includes(p)));
  assert.equal(manifest.host_permissions,undefined);
  assert.ok(!manifest.permissions.includes('cookies'));
  assert.ok(manifest.permissions.includes('declarativeNetRequestWithHostAccess'));
  const sets=manifest.declarative_net_request.rule_resources.filter(s=>s.enabled);
  const rules=sets.flatMap(s=>JSON.parse(fs.readFileSync(require.resolve('../extension/'+s.path),'utf8')));
  assert.deepEqual(rules.map(r=>r.condition.urlFilter).sort(),[
    '|https://api.bilibili.com/pgc/player/web/v2/playurl?',
    '|https://api.bilibili.com/x/player/wbi/playurl?'
  ]);
  for(const rule of rules){
    assert.deepEqual(rule.condition.initiatorDomains,['lbejlpnolbjlimbdplmfjokcigkgepkd']);
    assert.deepEqual(rule.condition.resourceTypes,['xmlhttprequest']);
    assert.deepEqual(rule.condition.requestMethods,['get']);
    assert.deepEqual(rule.action,{type:'modifyHeaders',requestHeaders:[{header:'Referer',operation:'set',value:'https://www.bilibili.com/'}]});
  }
});

// 抖音播放查询仅由本地组件发起。所有后台测试都验证只向对应端口发回结果。
function dyBrowserTest({allowed=true,existing=false,takeover=false,pending=false,revoke=false,urls}={}) {
  const id='7719846097094479154',url='https://www.douyin.com/video/'+id;
  const calls=[],removed=[],changes=[];
  const tab={id:34,url,active:existing};
  let release;
  const wait=new Promise(r=>{release=r;});
  const browser={
    permissions:{contains:async p=>allowed && p.origins?.join()==='https://www.douyin.com/*' && p.permissions?.join()==='scripting'},
    tabs:{
      async query(options){calls.push('query');return existing?[tab]:[];},
      async create(o){calls.push('create');assert.equal(o.active,false);return {...tab,active:false,url:o.url};},
      async get(i){assert.equal(i,34);return tab;},
      async update(i,o){assert.equal(i,34);changes.push(o);return tab;},
      async remove(i){removed.push(i);}
    },
    scripting:{async executeScript(query){
      calls.push('execute');assert.equal(query.target.tabId,34);assert.equal(query.world,'MAIN');assert.equal(query.args[0],id);
      if (pending) await wait;
      if (revoke) allowed=false;
      if (takeover) tab.active=true;
      return [{result:{state:'ok',id,secret:'private data',duration:12345,title:'测试',tracks:[
        {width:1920,height:1080,codec:'h264',size:900,urls:urls||['https://v1.douyinvod.com/clip.mp4?test=temporary'],token:'private data'}]}}];
    }}
  };
  const {host,connect,idle}=start(browser),ui=connect();
  host.onMessage.fire({...idle,canDouyin:true});
  const play={status:'douyin',id:'42',douyin:{id,download:true}};
  return {host,ui,play,calls,changes,removed,release};
}

test('撤销抖音授权后不再转发已打开页面返回的结果',async()=>{
  const {host,play}=dyBrowserTest({existing:true,revoke:true});
  host.onMessage.fire(play);
  await nextTick();
  assert.equal(host.messages[0]?.douyin?.state,'permission');
  assert.equal(JSON.stringify(host.messages).includes('douyinvod'),false);
});

test('抖音主页面传回的畸形媒体地址在进入本地消息前被剔除',async()=>{
  const good='https://v1.douyinvod.com/video.mp4';
  for(const bad of ['https://v1.douyinvod.com/',good+'#',good+'\x01','https://a..b.douyinvod.com/media',
    'https:v1.douyinvod.com/clip','https://v1.douyinvod.com/'+'中'.repeat(1000)]) {
    const {host,play}=dyBrowserTest({existing:true,urls:[bad,good]});
    host.onMessage.fire(play);
    await nextTick();
    assert.deepEqual(Array.from(host.messages[0]?.douyin.tracks[0].urls),[good]);
  }
});

test('使用已打开的抖音详情页，不关闭或静音原页，临时地址只到本地下载端',async()=>{
  const {host,ui,play,calls,changes,removed}=dyBrowserTest({existing:true});
  host.onMessage.fire(play);await nextTick();
  const reply=host.messages.at(-1);
  assert.equal(reply?.action,'douyinResult');
  assert.equal(reply.douyin?.state,'ok');
  assert.equal(reply.douyin?.id,play.douyin.id);
  assert.match(JSON.stringify(reply),/temporary/);
  assert.doesNotMatch(JSON.stringify(reply),/private data/);
  assert.doesNotMatch(JSON.stringify(ui.messages),/temporary|private data|douyinvod/);
  assert.deepEqual(calls,['query','execute']);
  assert.deepEqual(changes,[]);assert.deepEqual(removed,[]);
  ui.onMessage.fire({action:'douyinResult',id:'42',douyin:{}});
  assert.equal(host.messages.length,1);
});

test('仅为指定抖音作品创建静音后台标签，关闭自己创建的页面并保留用户接管的页面',async()=>{
  for (const takeover of [false,true]) {
    const {host,play,calls,changes,removed}=dyBrowserTest({takeover});
    host.onMessage.fire({...play,douyin:{id:play.douyin.id}});await nextTick();
    assert.equal(host.messages.at(-1)?.douyin?.state,'ok');
    assert.doesNotMatch(JSON.stringify(host.messages),/temporary|private data/);
    assert.ok(calls.includes('create'));
    assert.ok(changes.some(x=>x.muted===true));
    assert.deepEqual(removed,takeover?[]:[34]);
  }
});

test('授权缺失和无效作品号不会访问标签页，取消和断开连接会回收临时页',async()=>{
  for (const allowed of [false,true]) {
    const {host,play,calls}=dyBrowserTest({allowed});
    if(allowed) play.douyin.id='../wrong';
    host.onMessage.fire(play);await nextTick();
    assert.equal(host.messages.at(-1)?.douyin?.state,allowed?'invalid':'permission');
    assert.equal(calls.length,0);
  }
  for(const action of ['cancel','disconnect']) {
    const {host,play,release,removed}=dyBrowserTest({pending:true});
    host.onMessage.fire(play);await nextTick();
    if(action==='disconnect') host.disconnect();
    else host.onMessage.fire({status:'douyinCancel',id:play.id});
    // 即便标签页脚本尚未返回也要停止等待，回收页面及并发名额。
    await nextTick();
    assert.deepEqual(removed,[34]);
    release();await nextTick();
    assert.deepEqual(host.messages,[]);
  }
});

// 两窗口都从同一旧快照发出动作。后台必须合并单项勾选并把同一份小回执交给双方。
function twoWindows(count=3) {
  const app=start(),a=app.connect(),b=app.connect(true);
  app.host.onMessage.fire({...app.idle,canRefresh:true});
  const send=(phase,items=[])=>app.host.onMessage.fire({status:'catalog',id:'list',phase,items});
  send('results',Array.from({length:count},(_,i)=>({link:i+1,title:'视频 '+(i+1)})));
  return {...app,a,b,send};
}
test('并发勾选合并且向两个窗口回执，单行变更不重发 1000 张卡片',()=>{
  const {connect,a,b,host}=twoWindows(1000);
  const pick=(ui,link,checked=true)=>ui.onMessage.fire({action:'selection',id:'list',link,checked,round:0});
  pick(a,1);pick(b,1000);
  for (const ui of [a,b]) {
    const [x,y]=ui.messages.slice(-2);
    assert.equal(x.status,'selection');
    assert.equal(y.status,'selection');
    assert.equal(x.link,1);assert.equal(y.link,1000);
    assert.equal(y.revision,x.revision+1);
    assert.ok(JSON.stringify(y).length<200);
  }
  const read=()=>[...connect().messages.at(-1).catalog.selected];
  assert.deepEqual(read(),[1,1000]);
  pick(b,1,false);pick(a,2);
  assert.deepEqual(read(),[2,1000]);
  a.onMessage.fire({action:'selection',id:'list',all:true,checked:true});
  assert.equal(read().length,1000);
  b.onMessage.fire({action:'selection',id:'list',all:true,checked:false});
  assert.deepEqual(read(),[]);
  assert.equal(host.messages.length,0);
});

test('乱序、重复和撤销勾选保持行号有序，试看回执同步移除画质',()=>{
  const {connect,a,b,send}=twoWindows(8);
  for (const [n,link] of [8,4,2,1,4,7,6].entries()) {
    (n%2?a:b).onMessage.fire({action:'selection',id:'list',link,checked:true,round:0});
  }
  const current=()=>connect().messages.at(-1).catalog;
  assert.deepEqual([...current().selected],[1,2,4,6,7,8]);
  for(const link of [2,8,2,5]) a.onMessage.fire({action:'selection',id:'list',link,checked:false,round:0});
  assert.deepEqual([...current().selected],[1,4,6,7]);
  send('resolving');
  send('resolving',[{link:4,status:'resolved',options:[{height:720}]}]);
  a.onMessage.fire({action:'format',id:'list',link:4,option:1,round:1});
  send('resolved',[{link:4,status:'preview'}]);
  assert.deepEqual([...current().selected],[1,6,7]);
  assert.equal(current().choices[4],undefined);
  b.onMessage.fire({action:'selection',id:'list',all:true,checked:true});
  assert.deepEqual([...current().selected],[1,2,3,5,6,7,8]);
});

test('旧勾选或旧画质轮次不能把另一窗口的变化带入下载',()=>{
  const {connect,a,b,host,send}=twoWindows();
  const options=[{height:1080},{height:720}];
  a.onMessage.fire({action:'selection',id:'list',link:1,checked:true});
  const start={action:'startSelected',id:'list',selected:[1],revision:a.messages.at(-1).revision,round:0};
  b.onMessage.fire({action:'selection',id:'list',link:2,checked:true});
  a.onMessage.fire(start);
  assert.equal(host.messages.length,0);
  assert.equal(a.messages.at(-1).status,'note');
  assert.deepEqual([...a.messages.at(-2).catalog.selected],[1,2]);
  send('resolving');send('resolved',[{link:1,options}]);
  const before=connect().messages.at(-1).catalog.round;
  a.onMessage.fire({action:'format',id:'list',link:1,option:2,round:before});
  assert.equal(b.messages.at(-1).option,2);
  assert.equal(a.messages.at(-1).status,'format');
  send('resolving');send('resolved',[{link:1,options:[...options].reverse()}]);
  b.onMessage.fire({action:'format',id:'list',link:1,option:2,round:before});
  const now=connect().messages.at(-1).catalog;
  assert.ok(now.round>before);
  assert.equal(now.choices[1],undefined);
  a.onMessage.fire({...start,round:now.round,revision:now.revision,selected:[1,2],folder:'D:\\new'});
  assert.equal(host.messages.at(-1)?.folder,'D:\\new');
});

test('解析和下载均拒绝重复编号与错误集合，重新解析无需发送上一轮的画质',()=>{
  const {host,send,a}=twoWindows();
  send('resolving');
  send('resolved',[{link:2,status:'resolved',options:[{height:720}]}]);
  a.onMessage.fire({action:'format',id:'list',link:2,option:1,round:1});
  for (const link of [1,2]) a.onMessage.fire({action:'selection',id:'list',link,checked:true});
  const req={id:'list',round:1,revision:a.messages.at(-1).revision};
  for (const action of ['resolve','startSelected']) {
    for (const selected of [null,[],[1,3],[1,1,2],[1,2,3]]) {
      a.onMessage.fire({...req,action,selected,formats:{2:1}});
      assert.equal(a.messages.at(-1).status,'note');
    }
  }
  a.onMessage.fire({...req,action:'startSelected',selected:[1,2]});
  assert.equal(host.messages.length,0);
  a.onMessage.fire({...req,action:'resolve',selected:[2,1]});
  assert.equal(host.messages.at(-1).action,'resolve');
});

test('解析中拒绝切换目录，匹配的目录回执才能解除选择状态',()=>{
  const {a,b,host,send,idle,connect}=twoWindows();
  send('resolving');
  b.onMessage.fire({action:'choose'});
  assert.equal(host.messages.length,0);
  assert.equal(b.messages.at(-1).status,'note');
  send('resolved');
  a.onMessage.fire({action:'choose'});
  const picker=host.messages.at(-1)?.picker;
  assert.ok(Number.isInteger(picker)&&picker>0);
  host.onMessage.fire({...idle,canRefresh:true,picker:picker+1});
  host.onMessage.fire({status:'note',message:'临时提示'});
  assert.equal(connect().messages.at(-1).choosing,true);
  host.onMessage.fire({status:'note',picker,message:'请等待解析完成'});
  assert.equal(connect().messages.at(-1).choosing,false);
  b.onMessage.fire({action:'edit',id:'list'});
  assert.equal(host.messages.at(-1).action,'edit');
});

test('空闲刷新保留勾选，运行中不改保存位置，分页与两种恢复均能送达',()=>{
  const {a,host,idle}=twoWindows();
  a.onMessage.fire({action:'selection',id:'list',link:2,checked:true});
  a.onMessage.fire({action:'refreshFolder',folder:idle.folder});
  assert.equal(host.messages.at(-1)?.action,'refreshFolder');
  host.onMessage.fire({...idle,folder:'E:\\new'});
  assert.deepEqual([...a.messages.at(-1).catalog.selected],[2]);
  host.onMessage.fire({status:'failed',id:'job',failed:1,paused:1});
  a.onMessage.fire({action:'refreshFolder'});
  a.onMessage.fire({action:'page',id:'job',page:2});
  a.onMessage.fire({action:'retryFailed',id:'job'});
  host.onMessage.fire({status:'paused',id:'job'});
  a.onMessage.fire({action:'resumeAll',id:'job'});
  assert.deepEqual(host.messages.map(m=>m.action),['refreshFolder','page','retryFailed','resumeAll']);
  assert.equal(host.messages[1].page,2);
});

// 新一轮只清除选中的行，未选行的手选画质、权限状态和大小应保留。
test('只解析勾选行，拒绝过期选择，保留其他行的画质',()=>{
  const {connect,host,send,a,b}=twoWindows();
  const options=[{height:1080},{height:720}];
  send('resolving');
  send('resolved',[1,2,3].map(link=>({link,status:'resolved',options,size:789,biliAccess:'login'})));
  a.onMessage.fire({action:'format',id:'list',link:1,option:2,round:1});
  b.onMessage.fire({action:'selection',id:'list',link:2,checked:true,round:1});
  const req={action:'resolve',id:'list',selected:[2],round:1,revision:b.messages.at(-1).revision};
  a.onMessage.fire({...req,revision:0});
  assert.equal(host.messages.length,0);
  b.onMessage.fire(req);
  assert.deepEqual([...host.messages.at(-1).selected],[2]);
  host.onMessage.fire({status:'catalog',phase:'resolving',id:'list',targets:[2],total:1,completed:0});
  const c=connect().messages.at(-1).catalog;
  assert.equal(c.choices[1],2);
  assert.equal(c.items[0].size,789);
  assert.equal(c.items[0].status,'resolved');
  assert.equal(c.items[0].biliAccess,'login');
  assert.equal(c.items[1].options,undefined);
  assert.equal(c.items[1].status,'pending');
  send('results');
  assert.equal(connect().messages.at(-1).catalog.choices[1],2);
  send('resolving');
  assert.equal(connect().messages.at(-1).catalog.choices[1],undefined);
});

test('bilibili 保留同轨备用地址，限量去重，解析和弹窗均不接收地址',async()=>{
  const good='https://backup.bilivideo.cn/media.m4s';
  const other='https://other.bilivideo.com/media.m4s';
  const bad='https://outside.example/media.m4s';
  const track={...video,backup_url:[bad,video.base_url,good,good,other,'https://extra.bilivideo.com/v']};
  for(const download of [false,true]){
    const {host,ui}=browserSession({code:0,data:{dash:{video:[track],audio:[{...track,id:30280}]},
      durl:[{url:video.base_url,backup_url:[bad,good],length:10000}]}});
    host.onMessage.fire({...play,bili:{bvid:'BV1GJ411x7h7',cid:18,download}});
    await nextTick();
    const result=host.messages.at(-1).bili;
    assert.doesNotMatch(JSON.stringify(ui.messages),/bilivideo/);
    if(!download){assert.doesNotMatch(JSON.stringify(result),/bilivideo/);continue;}
    for(const stream of [result.info.dash.video[0],result.info.dash.audio[0]]){
      assert.deepEqual(Array.from(stream.backup_url||[]),[good,other]);
    }
    assert.deepEqual(Array.from(result.info.durl[0].backup_url||[]),[good]);
    assert.doesNotMatch(JSON.stringify(result),/outside|extra\.bilivideo/);
  }
});

test('下载预检仅回发请求窗口，丢弃过期回执且不占用下载锁',()=>{
  const {a,b,host,idle,connect}=twoWindows();
  host.onMessage.fire({...idle,canPlan:true});
  assert.equal(a.messages.at(-1).planReady,true);
  assert.equal(b.messages.at(-1).planReady,true);
  a.onMessage.fire({action:'selection',id:'list',link:1,checked:true});
  const req={action:'plan',id:'list',selected:[1],formats:{},revision:1,round:0,ticket:9,concurrency:2};
  a.onMessage.fire(req);
  const first=host.messages.at(-1);
  assert.equal(first?.action,'plan');
  b.onMessage.fire(req);
  const second=host.messages.at(-1);
  assert.notEqual(first.ticket,second.ticket);
  const reply=m=>host.onMessage.fire({id:'list',status:'plan',ticket:m.ticket,revision:m.revision,plan:{outputFree:200}});
  reply(first);
  assert.equal(a.messages.at(-1).status,'plan');
  assert.equal(a.messages.at(-1).ticket,9);
  assert.notEqual(b.messages.at(-1).status,'plan');
  a.onMessage.fire({action:'selection',id:'list',link:3,checked:true});
  reply(second);
  assert.equal(b.messages.at(-1).status,'selection');
  const latest=connect().messages.at(-1);
  assert.equal(latest.status,'idle');
  assert.deepEqual([...latest.catalog.selected],[1,3]);
  b.onMessage.fire({...req,ticket:10});
  assert.equal(host.messages.length,2);
});

test('重复项确认只在发起窗口出现，跳过后卡片与队列顺序一致',()=>{
  const {a,b,host,idle}=twoWindows();
  host.onMessage.fire({...idle,canPlan:true});
  a.onMessage.fire({action:'selection',id:'list',all:true,checked:true});
  const req={action:'startSelected',id:'list',selected:[1,2,3],formats:{},revision:1,round:0,ticket:7,concurrency:2};
  a.onMessage.fire(req);
  const sent=host.messages.at(-1);
  host.onMessage.fire({id:'list',status:'plan',ticket:sent.ticket,revision:1,plan:{confirm:true,duplicates:[1,3]}});
  assert.equal(a.messages.at(-1).plan?.confirm,true);
  assert.notEqual(b.messages.at(-1).status,'plan');
  a.onMessage.fire({...req,repeat:'skip',duplicates:[1,3]});
  assert.equal(host.messages.at(-1).repeat,'skip');
  host.onMessage.fire({status:'preparing',links:1,items:[{link:1,status:'queued'}]});
  for(const p of [a,b])assert.equal(p.messages.at(-1).items[0].title,'视频 2');
});

test('备用地址过长时先裁剪备线，保持可用主线路和消息上限',async()=>{
  const tracks=Array.from({length:28},(_,i)=>({...video,id:i+10,base_url:'https://main.bilivideo.com/v'+i,
    backup_url:[1,2].map(n=>'https://b'+n+'.bilivideo.com/media/'+i+'?q='+'b'.repeat(8000))}));
  const {host}=browserSession({code:0,data:{dash:{video:tracks,audio:tracks.slice(0,6)}}});
  host.onMessage.fire({...play,bili:{bvid:'BV1GJ411x7h7',cid:18,download:true}});
  await nextTick();
  const r=host.messages.at(-1).bili;
  assert.equal(r.info?.dash.video.length,28);
  assert.equal(r.info.dash.audio.length,6);
  assert.ok(r.info.dash.video.every((row,i)=>row.base_url===tracks[i].base_url));
  assert.ok(Buffer.byteLength(JSON.stringify(r))<=480*1024);
});

test('局部解析保留每项最初的画质偏好，避免错误套用下一批的推荐',()=>{
  const {host,connect}=twoWindows();
  const frame=(phase,quality,items=[],targets)=>host.onMessage.fire({status:'catalog',phase,id:'list',quality,items,targets});
  const options=[{height:1080},{height:720}];
  frame('resolving','best');
  frame('resolved','best',[1,2].map(link=>({link,status:'resolved',options,preferred:1})));
  frame('resolving','720',[],[2]);
  frame('resolved','720',[{link:2,status:'resolved',options,preferred:2}]);
  const rows=connect().messages.at(-1).catalog.items;
  assert.equal(rows[0].probedQuality,'best');
  assert.equal(rows[1].probedQuality,'720');
});
