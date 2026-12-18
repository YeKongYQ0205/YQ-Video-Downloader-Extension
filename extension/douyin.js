'use strict';

// 只在用户添加抖音作品时申请。短链由本地组件展开，播放地址也由本地组件请求。
const douyinOrigin='https://www.douyin.com';
const douyinBase=douyinOrigin+'/video/';
const douyinPermission={permissions:['scripting'],origins:[douyinOrigin+'/*']};
const douyinID=id=>typeof id==='string' && /^[1-9]\d{0,19}$/.test(id);

// null 表示其他网站。抖音链接仅保留短码或作品号，避免把分享者参数带到检索、续传记录中。
function douyinLink(raw) {
  const u=raw instanceof URL ? raw : new URL(raw);
  if (!/^(?:(?:www|m|v|live)\.)?douyin\.com$|^(?:www\.)?iesdouyin\.com$/.test(u.hostname)) return null;
  const invalid={error:'请粘贴抖音单条视频的分享链接，或在播放时点「使用当前页」。'};
  if (u.port || u.username || u.password || !/^https?:$/.test(u.protocol) || u.hostname==='live.douyin.com') return invalid;
  if (u.hostname==='v.douyin.com') {
    const code=u.pathname.match(/^\/([A-Za-z0-9_-]{1,64})\/?$/)?.[1];
    return code ? {url:'https://v.douyin.com/'+code+'/'} : invalid;
  }
  const path=u.pathname.match(/^\/(?:share\/)?video\/([1-9]\d{0,19})\/?$/)?.[1];
  const modal=u.searchParams.get('modal_id');
  if (/^\/(?:share\/)?note\//.test(u.pathname) || path && modal && path!==modal) return invalid;
  const id=path||modal;
  return douyinID(id) ? {url:douyinBase+id,id} : invalid;
}

// 由 scripting.executeScript 独立序列化到主页面。函数不能依赖扩展作用域。
// 只读已渲染的播放器，不写网页、不监听网络，也不取下载按钮的地址或浏览器凭证。
function readDouyinPage(expected,download) {
  const site='https://www.douyin.com';
  if (location.origin!==site) return {state:'changed'};
  const here=new URL(location.href);
  const direct=here.pathname.match(/^\/video\/([1-9]\d{0,19})\/?$/)?.[1];
  const modal=here.searchParams.get('modal_id');
  const route=modal||direct;
  if (expected && route && expected!==route) return {state:'changed'};
  if (/^\/(?:note|live)\//.test(here.pathname)) return {state:'unavailable'};
  const validID=id=>typeof id==='string' && /^[1-9]\d{0,19}$/.test(id);
  const fixed=(n,max)=>Number.isSafeInteger(n) && n>0 && n<=max ? n : 0;
  const key=x=>typeof x==='string' && /^[\w.-]{1,256}$/.test(x) ? x : '';
  const list=a=>Array.isArray(a)?a:[];
  const protectedMedia=obj=>!!(obj?.isDrm || obj?.isDRM || obj?.is_drm || obj?.drmType>0 ||
    obj?.isEncrypted || obj?.playerAccessKey || obj?.encrypt===1);
  const valid=(s,cover=false)=>{
    if (typeof s!=='string'||s.length>8192||/[\s\\]/.test(s)) return '';
    try {
      const u=new URL(s);
      if (u.protocol!=='https:' || u.username || u.password || u.port || u.hash || u.pathname==='/') return '';
      const ok=cover ? /\.(?:douyinpic\.com|douyinpic\.cn|byteimg\.com)$/.test(u.hostname) :
        /\.douyinvod\.(?:com|cn)$/.test(u.hostname);
      return ok ? u.href : '';
    } catch {return '';}
  };
  const sources=a=>{
    const links=a?.urlList || a?.url_list || a;
    const out=[];
    for (const item of (Array.isArray(links)?links:[links]).slice(0,12)) {
      const url=valid(item?.src || item?.url || item);
      if (url && !out.includes(url)) out.push(url);
      if (out.length>=3) break;
    }
    return out;
  };
  // 推荐流会同时保留上一条和下一条。先按可见面积定位播放器，只读当前节点的上级组件。
  const players=[];
  for (const v of document.querySelectorAll('video')) {
    const box=v.getBoundingClientRect();
    const area=Math.max(0,Math.min(innerWidth,box.right)-Math.max(0,box.left))*
      Math.max(0,Math.min(innerHeight,box.bottom)-Math.max(0,box.top));
    if (area<4096) continue;
    const css=getComputedStyle(v);
    if (css.display==='none' || css.visibility==='hidden' || css.opacity==='0') continue;
    players.push({v,area});
  }
  players.sort((a,b)=>Number(a.v.paused)-Number(b.v.paused) || b.area-a.area);
  const player=players[0]?.v;
  if (!player) {
    const text=(document.body?.innerText||'').slice(0,2500);
    if (/安全验证|验证码|请完成.{0,8}验证|登录后即可观看|登录后观看|请先登录/.test(text)) return {state:'verify'};
    if (/作品已删除|视频已删除|作品不存在|视频不存在|暂时无法观看|作品已下架|该内容暂时无法查看/.test(text)) return {state:'unavailable'};
    return {state:'loading'};
  }
  if (player.mediaKeys) return {state:'protected'};
  // 普通视频可能使用 blob:，它本身没有可下载的完整内容。
  // 从当前播放器持有的作品对象读取播放清单，避免在全页搜索时匹配到预加载数据。
  let info;
  for (let el=player;el && !info;el=el.parentElement) {
    const handle=Object.keys(el).find(k=>k.startsWith('__reactFiber$'));
    if (!handle) continue;
    let node=el[handle];
    for (let i=0;node && i<32;i++,node=node.return) {
      const props=node.memoizedProps;
      const current=props?.awemeInfo || props?.aweme || props?.videoDetail;
      if (current?.video && (current.awemeId || current.aweme_id)) {info=current;break;}
    }
  }
  const id=info ? info.awemeId||info.aweme_id : direct;
  if (!validID(id)) return {state:'loading'};
  if (expected && expected!==id || route && id!==route) return {state:'changed'};
  if (info?.isAds || info?.isPrivate || info?.isDelete || info?.isImage || info?.awemeType===68 ||
      info?.status?.isPrivate || info?.status?.isDelete || info?.canPlay===false) return {state:'unavailable'};
  const video=info?.video;
  if (protectedMedia(info)||protectedMedia(video)) return {state:'protected'};
  if (info?.isPreview || video?.isPreview || info?.isTrySee || info?.isTrial ||
      info?.entertainmentPreviewConfig?.isPreview) return {state:'preview'};
  const tracks=[];
  const audio=list(video?.bitRateAudioList || video?.bit_rate_audio_list);
  let locked=false;
  function add(r,root=false) {
    if (!r || tracks.length>=48) return;
    if (protectedMedia(r)) {locked=true;return;}
    const format=String(r.videoFormat||r.format||'mp4').toLowerCase();
    const split=format==='dash' || !!r.audioFileId || !!r.audio_file_id;
    if (!split && format!=='mp4') return;
    const width=fixed(r.width,16384),height=fixed(r.height,16384);
    const urls=sources(r.playAddr||r.play_addr);
    if (!width || !height || !urls.length) return;
    const codec=r.isH265===1 || r.isH265===true ? 'h265' :
      r.isH265===0 || r.isH265===false ? 'h264' : 'unknown';
    const track={width,height,split,codec,needAudio:split || audio.length>0 || r.audioChannels>0,
      size:fixed(r.dataSize || r.playAddrSize || r.play_addr?.data_size,32*2**30),
      bitrate:fixed(r.bitRate || r.bit_rate,1e9)};
    if (download) {
      track.urls=urls;
      track.fileID=key(root ? r.playAddrFileHash : r.fileId || r.file_id);
    }
    if (split) {
      const pair=key(r.audioFileId||r.audio_file_id);
      const a=pair && audio.find(a=>key(a?.fileId||a?.file_id)===pair);
      if (!a || protectedMedia(a)) return;
      const links=sources(a.urlList||a.url_list||a.playAddr);
      if (!links.length) return;
      track.audio={size:fixed(a.size||a.dataSize,32*2**30)};
      if (download) Object.assign(track.audio,{urls:links,fileID:pair});
    }
    tracks.push(track);
  }
  for (const r of list(video?.bitRateList||video?.bit_rate).slice(0,48)) add(r);
  if (!tracks.length && video && !locked) add(video,true);
  // 没有作品元数据时，只接受唯一且明确属于当前详情页的标准视频源。
  if (!info && direct && !modal && players.length===1 && player.readyState>=1 &&
      player.closest('[data-e2e="video-detail"],[data-e2e="player-container"]')) {
    add({width:player.videoWidth,height:player.videoHeight,playAddr:player.currentSrc});
  }
  if (!tracks.length) return {state:locked?'protected':'loading'};
  const duration=fixed(video?.duration,36e8)||fixed(Math.round(player.duration*1000),36e8);
  const title=typeof info?.desc==='string' ? info.desc : document.title.replace(/\s*[-_]\s*抖音\s*$/,'');
  return {state:'ok',id,title:title.slice(0,240),cover:valid(video?.cover,true),duration,tracks};
}

// 导航或未响应的网页可能迟迟不结束脚本执行。暂停、取消和超时都能释放等待，迟到的结果不再使用。
async function inspectDouyinTab(tabId,expected='',download=false,signal) {
  if (signal?.aborted) return {state:'loading'};
  let finish;
  const stopped=new Promise(resolve=>{finish=()=>resolve([]);});
  const timer=setTimeout(finish,4500);
  signal?.addEventListener('abort',finish,{once:true});
  try {
    const frames=chrome.scripting.executeScript({
      target:{tabId},world:'MAIN',func:readDouyinPage,args:[expected,download]
    });
    const [frame]=await Promise.race([frames,stopped]);
    const result=frame?.result;
    // 主页面可以影响注入函数的结果。详情页只能确认同一作品，推荐流才允许补全作品号。
    if (result?.state==='ok' && (!douyinID(result.id) || expected && result.id!==expected)) return {state:'changed'};
    return result || {state:'loading'};
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort',finish);
  }
}
