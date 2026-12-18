'use strict';

const test=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');

const id='7719846097094479154', other='7719846097094479155';
const page='https://www.douyin.com/video/'+id;
const play='https://v11.douyinvod.com/path/video.mp4?test=temporary';
const source=name=>fs.readFileSync(require.resolve('../extension/'+name),'utf8');
const script=source('douyin.js');
const popup=source('popup.js');
const parse=popup.slice(popup.indexOf('function parse('),popup.indexOf('function preview('));

test('拒绝浏览器会静默改写的路径分隔符、控制字符和超长主机',()=>{
  const env=vm.createContext({URL});
  vm.runInContext(script+'\n'+parse,env);
  for (const s of ['https://example.test/clip\\a.mp4','https://example.test/\x01a.mp4',
    'https://'+'a'.repeat(254)+'/clip.mp4']) assert.ok(env.parse(s).error);
  assert.equal(env.parse('https://example.test/clip%20a.mp4').urls[0],'https://example.test/clip%20a.mp4');
});

test('直接输入的中文文件名和查询保留内部标点，分享文案只裁剪外部标点',()=>{
  const env=vm.createContext({URL});
  vm.runInContext(script+'\n'+parse,env);
  for (const raw of ['https://example.test/片名（上）.mp4','https://example.test/片名，打开花园.mp4',
    'https://example.test/a.mp4?title=甲，下载版&part=2','https://example.test/a.mp4?title=甲，乙&part=2',
    'https://example.test/n?a=https://example.test/other','https://[::1]/a[b].mp4']) {
    assert.deepEqual([...env.parse(raw).urls],[new URL(raw).href]);
  }
  const a='https://example.test/片段（上）.mp4', b='https://example.test/b.mp4';
  for (const s of [a+','+b,'（'+a+'），'+b,'分享 '+a+'，点击这里 '+b]) {
    assert.deepEqual([...env.parse(s).urls],[new URL(a).href,b]);
  }
});

test('保留接近长度上限的路径和多段操作词，只剥离最后一段的提示和句尾标点',()=>{
  const env=vm.createContext({URL});
  vm.runInContext(script+'\n'+parse,env);
  const base='https://example.test/';
  for (const path of ['.'.repeat(8000)+'end','文件，打开。下载版.mp4','片名，查看/第一集','片名，查看&name=名称']) {
    const u=base+path;
    assert.deepEqual([...env.parse(u+'，点击这里。打开').urls],[new URL(u).href]);
    assert.deepEqual([...env.parse(u+'。；！').urls],[new URL(u).href]);
  }
  assert.deepEqual([...env.parse(base+'x.mp4'+',;！'.repeat(3000)).urls],[base+'x.mp4']);
});

test('粘贴完整分享文案、详情页和弹窗时提取原始十进制作品号，去掉追踪参数并保留其他站点',()=>{
  const env=vm.createContext({URL});
  vm.runInContext(script+'\n'+parse,env);
  const result=env.parse('5.82 12/12 :6pm WZM:/ 分享文案 # 测试 https://v.douyin.com/RSjGGwrvWZQ/?from=copy 复制此链接，打开抖音！\n'+
    page+'?from=share。\nhttps://www.douyin.com/user/example?modal_id='+id+' https://www.iesdouyin.com/share/video/'+id+'/ https://example.org/video?a=1');
  assert.deepEqual([...result.urls],['https://v.douyin.com/RSjGGwrvWZQ/',page,'https://example.org/video?a=1']);
  assert.deepEqual([...env.parse('分享 https://v.douyin.com/AbC123/复制此链接').urls],['https://v.douyin.com/AbC123/']);
  assert.ok(env.parse('https://www.douyin.com/note/'+id).error);
  assert.ok(env.parse('https://www.douyin.com/user/abc').error);
  assert.ok(env.parse('https://v.douyin.com/a/b/c').error);
  assert.ok(env.parse(page+'?modal_id='+other).error);
  assert.equal(env.parse('https://www.douyin.com.invalid/video/'+id).urls[0],'https://www.douyin.com.invalid/video/'+id);
});

test('竖屏使用短边标注与选择画质，其他站点保持限高逻辑',()=>{
  const src=source('controls.js');
  const code=src.slice(src.indexOf('function qualityNumbers('),src.indexOf('function qualityNumbers(')+src.slice(src.indexOf('function qualityNumbers(')).indexOf('\n}',src.slice(src.indexOf('function qualityNumbers(')).indexOf('function choiceIndex('))+2);
  const ctx=vm.createContext({prefs:{quality:'720'}});
  vm.runInContext(code,ctx);
  const options=[{width:1080,height:1920,edge:1080},{width:720,height:1280,edge:720},{width:540,height:960,edge:540}];
  assert.equal(ctx.choiceIndex({link:1,options},{choices:{}}),2);
  assert.equal(ctx.choiceIndex({link:1,options},{choices:{1:1}}),1);
  assert.equal(ctx.choiceIndex({link:1,options:options.map(({height,width})=>({height,width}))},{choices:{}}),3);
});

// 使用纯测试数据模拟不同播放器，不从外部网页读取凭证或测试数据。
function entry(awemeId=id){
  return {awemeId,desc:'测试标题',download:{allowDownload:false,url:'not-for-use'},video:{
    width:720,height:1280,duration:160299,cover:'https://p3.douyinpic.com/cover.jpeg',
    bitRateList:[
      {fileId:'full',width:720,height:1280,format:'mp4',isH265:0,dataSize:5000,bitRate:650000,playAddr:[{src:play},{src:'http://bad.invalid'}]},
      {fileId:'separate',width:1080,height:1920,format:'dash',audioFileId:'pair',isH265:1,dataSize:8000,bitRate:900000,playAddr:[{src:play+'-large'}]}
    ],bitRateAudioList:[
      {fileId:'wrong',size:222,urlList:[{src:play+'-wrong'}]},
      {fileId:'pair',size:500,urlList:[{src:play+'-audio'}]}
    ]
  }};
}
function video(info,top=0){
  return {currentSrc:'blob:https://www.douyin.com/local',videoWidth:720,videoHeight:1280,readyState:4,duration:160.299,paused:false,
    getBoundingClientRect:()=>({width:480,height:800,top,bottom:top+800,left:0,right:480}),closest:()=>({}),
    parentElement:info?{'__reactFiber$player':{memoizedProps:{awemeInfo:info}}}:null};
}
function read(videos,expected=id,download=true,url=page,message=''){
  const env=vm.createContext({URL,location:new URL(url),innerWidth:1000,innerHeight:800,
    document:{body:{innerText:message},title:'测试标题',querySelectorAll:()=>videos,querySelector:()=>null},
    getComputedStyle:()=>({display:'block',visibility:'visible',opacity:'1'})});
  vm.runInContext(script,env);
  // Chrome 序列化注入函数时不会复制闭包，单独执行以捕获隐式的外部依赖。
  return vm.runInContext('('+env.readDouyinPage.toString()+')('+JSON.stringify(expected)+','+download+')',env);
}

test('未开启下载时使用实际播放的 MP4 和严格配对的 DASH，解析消息没有临时播放地址',()=>{
  const v=video(entry());
  const info=read([v],id,false);
  assert.equal(info.id,id);
  assert.equal(info.duration,160299);
  assert.equal(info.tracks.length,2);
  assert.doesNotMatch(JSON.stringify(info),/temporary|not-for-use|douyinvod/);
  const got=read([v]);
  assert.equal(got.state,'ok');
  assert.equal(got.tracks[0].codec,'h264');
  assert.equal(got.tracks[0].needAudio,true);
  assert.deepEqual([...got.tracks[0].urls],[play]);
  assert.equal(got.tracks[1].split,true);
  assert.equal(got.tracks[1].audio.urls[0],play+'-audio');
  assert.doesNotMatch(JSON.stringify(got),/wrong|not-for-use|bad\.invalid/);
});

test('当前页只选可见作品，排除预加载、广告和已切换作品',()=>{
  const front=video(entry()),next=video(entry(other),900);
  const feed='https://www.douyin.com/';
  assert.equal(read([next,front],'',false,feed).id,id);
  assert.notEqual(read([next,front],other,true,feed).state,'ok');
  assert.notEqual(read([video(entry(other))],id).state,'ok');
  assert.notEqual(read([video({...entry(),isAds:true})]).state,'ok');
  assert.notEqual(read([front],id,true,'https://evil.invalid/video/'+id).state,'ok');
});

test('受保护、试看、私密、缺音轨、陌生来源、未播放的页面不能生成有效下载项',()=>{
  for (const change of [
    x=>x.isPrivate=true,x=>x.isPreview=true,x=>x.video.isDrm=true,
    x=>{x.video.bitRateList=x.video.bitRateList.slice(1);x.video.bitRateAudioList=[];},
    x=>{for(const r of x.video.bitRateList)r.playAddr=[{src:'https://v.douyinvod.com.invalid/a'}];},
    x=>{for(const r of x.video.bitRateList)r.playerAccessKey='protected';}
  ]){
    const x=entry();change(x);
    assert.notEqual(read([video(x)]).state,'ok');
  }
  assert.notEqual(read([{...video(entry()),mediaKeys:{}}]).state,'ok');
  assert.notEqual(read([]).state,'ok');
  assert.equal(read([],id,true,page,'请完成下列验证后继续').state,'verify');
});

test('标准详情页可降级到明确对应的普通视频，信息流不能拿不明作品的直链',()=>{
  const v={...video(null),currentSrc:play};
  assert.equal(read([v]).tracks[0].urls[0],play);
  assert.notEqual(read([v],'',true,'https://www.douyin.com/').state,'ok');
  assert.notEqual(read([v],other).state,'ok');
});

test('扩展侧再次核对主页面回传的作品号，详情页不可替换用户指定的作品',async()=>{
  const env=vm.createContext({URL,setTimeout,clearTimeout,
    chrome:{scripting:{executeScript:async()=>[{result:{state:'ok',id:other}}]}}});
  vm.runInContext(script,env);
  assert.equal((await env.inspectDouyinTab(1,id)).state,'changed');
  assert.equal((await env.inspectDouyinTab(1)).id,other);
});
