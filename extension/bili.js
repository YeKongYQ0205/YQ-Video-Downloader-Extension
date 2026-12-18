'use strict';

// bilibili 会话请求集中在扩展后台。本地组件只传数字剧集号或 BV 号和分 P 的 cid。
// 域名、请求方法和路径都由扩展决定，避免让本地消息指定任意带登录状态的请求。
const biliOrigin='https://api.bilibili.com';
const biliPermission={origins:[biliOrigin+'/*']};
const biliNumber=n=>Number.isSafeInteger(n) && n>0;
const biliFlag=n=>n===true || n===1 || n==='1';
const biliProtected=f=>biliFlag(f.is_drm) || f.drm_type || f.content_protection;

// 本地消息按整数解码。缺省字段仍可省略，类型不符的整个响应在后台终止。
function biliInteger(value) {
  if (value==null) return undefined;
  if (!Number.isSafeInteger(value) || value<0) throw Error();
  return value;
}

// 浏览器按当前会话附带本站凭证。禁止重定向和响应缓存，不读取 Cookie，也不向本地组件转发请求头。
async function biliGet(path) {
  const response=await fetch(biliOrigin+path,{
    credentials:'include',cache:'no-store',redirect:'error',
    signal:AbortSignal.timeout(14000)
  });
  if (!response.ok || !response.body) throw Error();
  // 与本地公开接口使用相同的 8 MiB 上限。按解压后的实际字节计数，不能依赖 Content-Length。
  const reader=response.body.getReader();
  const decoder=new TextDecoder('utf-8',{fatal:true});
  let bytes=0, text='';
  try {
    for (;;) {
      const {done,value}=await reader.read();
      if (done) break;
      bytes+=value.byteLength;
      if (bytes>8*1024*1024) throw Error();
      text+=decoder.decode(value,{stream:true});
    }
    return JSON.parse(text+decoder.decode());
  } catch {
    await reader.cancel().catch(()=>{});
    throw Error();
  } finally {
    reader.releaseLock();
  }
}

// 并发解析时共享尚未完成的登录查询。请求结束就清除引用，登录状态只用于界面提示。
// 每次解析、正式下载和重试都重新取播放信息，以网站当次给出的权限为准。
let checkingBili;
// 仅向调用方返回登录、游客或未知三种状态，账号接口中的其他资料不参与下载。
function biliStatus() {
  if (!checkingBili) {
    checkingBili=chrome.permissions.contains(biliPermission).then(allowed=>{
      if (!allowed) throw Error();
      return biliGet('/x/web-interface/nav');
    }).then(({data,code})=>
      data?.isLogin===true ? 'login' : data?.isLogin===false || code===-101 ? 'guest' : 'unknown'
    ).catch(()=>'unknown').finally(()=>{checkingBili=null;});
  }
  return checkingBili;
}

// 同时兼容两类播放响应的主、备用地址字段，只接受限定媒体域下不带用户信息的 HTTPS 链接。
function biliMediaURLs(track) {
  const valid=new Set();
  const backups=[track.backup_url,track.backupUrl].filter(Array.isArray).flatMap(a=>a.slice(0,32));
  for (const raw of [track.base_url,track.baseUrl,track.url,...backups]) {
    const url=mediaAddress(raw,/\.bilivideo\.(?:com|cn)$/);
    if (url) valid.add(url);
    if (valid.size===3) break;
  }
  return [...valid];
}
// 只传判断画质、编码和大小所需的字段。解析阶段省略临时媒体地址，下载时才附带。
function biliTracks(tracks,download) {
  const result=[];
  if (tracks!=null && (!Array.isArray(tracks) || tracks.length>256)) throw Error();
  for (const f of tracks || []) {
    if (biliProtected(f)) continue;
    const [url,...backup_url]=biliMediaURLs(f);
    if (!url) continue;
    const {codecs}=f;
    if (codecs!=null && (typeof codecs!=='string' || codecs.length>128)) throw Error();
    const [id,width,height,size,codecid,bandwidth]=[f.id,f.width,f.height,f.size,f.codecid,f.bandwidth].map(biliInteger);
    result.push({id,width,height,size,codecid,codecs,bandwidth,...(download?{base_url:url,backup_url}:{})});
  }
  return result;
}
// 番剧与普通投稿使用不同的播放接口。先校验标识，再按响应结构取出相同含义的媒体字段。
async function biliPlayback(query) {
  let {ep,bvid,cid,download}=query||{};
  let path;
  download=download===true;
  if (biliNumber(ep)) path='/pgc/player/web/v2/playurl?fnval=12240&ep_id='+ep;
  else if (typeof bvid==='string' && /^BV[a-zA-Z0-9]{10}$/.test(bvid) && biliNumber(cid))
    path='/x/player/wbi/playurl?bvid='+bvid+'&cid='+cid+'&fnval=4048&fourk=1';
  else return {access:'invalid'};
  try {
    // 用户未授权时显式告知本地组件可走公开接口，避免无权限时尝试读取会话。
    if (!await chrome.permissions.contains(biliPermission)) return {access:'public'};
    const response=await biliGet(path);
    const {code,result,data}=response;
    const p=ep ? result || data : data;
    const v=ep ? p?.video_info : p;
    // 账号接口显示已登录时，番剧播放接口仍可能按游客处理。分开报告这种情况，防止误报已获高清权限。
    const session=p?.play_view_business_info?.user_status?.is_login;
    const access=biliFlag(session)?'login':await biliStatus();
    // 在最后一次异步查询后核对授权。撤权时连试看和登录状态也不再回传，不能触发公开接口重试。
    if (!await chrome.permissions.contains(biliPermission)) return {access:'error'};
    const mismatch=access==='login' && [false,0,'0'].includes(session);
    const detail=p?.play_check?.play_detail;
    // 网站返回的试看标记可能出现在多个层级，任一命中都提前结束，不把试看轨道送入画质列表。
    if (detail==='PLAY_PREVIEW' || p?.play_video_type==='preview' || biliFlag(v?.is_preview) ||
        biliFlag(v?.isPreview) || biliFlag(p?.is_preview) || biliFlag(p?.play_view_business_info?.is_preview))
      return {access:mismatch?'mismatch':access,preview:true};
    if (mismatch) return {access:'mismatch'};
    if (code!==0 || !v || detail==='PLAY_NONE' || p.play_video_type==='none') return {access,unavailable:true};
    if (biliProtected(v)) return {access,protected:true};
    const timelength=biliInteger(v.timelength), quality=biliInteger(v.quality);
    const info={timelength,quality,dash:{
      video:biliTracks(v.dash?.video,download),
      audio:biliTracks(v.dash?.audio,download)
    }};
    // 单文件直链少于标称时长且差值超过两秒时按试看处理，为时长取整和封装误差留出余量。
    if (v.durl?.length===1) {
      const direct=v.durl[0];
      if (biliProtected(direct)) return {access,protected:true};
      const [url,...backup_url]=biliMediaURLs(direct);
      const length=biliInteger(direct.length), size=biliInteger(direct.size);
      if (length>0 && length+2000<timelength) return {access,preview:true};
      if (url) info.durl=[{size,length,...(download?{url,backup_url}:{})}];
    }
    const episode=p.play_view_business_info?.episode_info;
    const title=episode ? [episode.title,episode.long_title].filter(x=>typeof x==='string').join(' ').slice(0,240) : undefined;
    return {access,info,title};
  } catch {
    // 已授权但接口请求失败时明确报错，防止下载在用户不知情时退回游客画质。
    return {access:'error'};
  }
}

// 仅对仍在使用的原连接回传结果，防止上一批的迟到消息被新的本地进程接收。
async function replyBili(port,{id,bili}) {
  if (typeof id!=='string' || !/^\d{1,16}$/.test(id)) return;
  let result=await biliPlayback(bili);
  // 按 UTF-8 实际字节数限制整条结果，为本地消息的动作、请求号等外围字段预留空间。
  // 很长的签名可能让备线超过消息上限。先减为每轨一条备线，再只保留主线。
  const encoder=new TextEncoder();
  for (let keep=1;encoder.encode(JSON.stringify(result)).length>480*1024;keep--) {
    if (keep<0 || !result.info) {result={access:'error'};break;}
    const {dash,durl}=result.info;
    for (const tracks of [dash?.video,dash?.audio,durl]) {
      for (const track of tracks || []) {
        if (keep && track.backup_url) track.backup_url=track.backup_url.slice(0,keep);
        else delete track.backup_url;
      }
    }
  }
  if (native===port) {
    try {port.postMessage({action:'biliResult',id,bili:result});} catch {}
  }
}
