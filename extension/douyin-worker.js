'use strict';

// 每个查询绑定当前本地端口。最多两个临时页面并行加载，避免批量检索时瞬间打开几十个标签页。
const douyinJobs=new Map();
const douyinHints=new Map();
const douyinTemporary=new Set();
const douyinQueue=[];
let douyinRunning=0;

function rememberDouyinTab({tabId,videoId}) {
  if (!Number.isInteger(tabId) || tabId<0 || !douyinID(videoId)) return;
  douyinHints.set(videoId,tabId);
  if (douyinHints.size>50) douyinHints.delete(douyinHints.keys().next().value);
}

// 主页面的返回值不可信，只向本地转发规定字段。检索时再次剔除所有播放地址。
function douyinSummary(raw,id,download) {
  const state=raw?.state;
  if (state!=='ok') return {state:['preview','protected','verify','unavailable','changed'].includes(state)?state:'loading'};
  if (raw.id!==id) return {state:'changed'};
  const num=(n,max)=>Number.isSafeInteger(n) && n>=0 && n<=max ? n : 0;
  const key=s=>typeof s==='string' && /^[\w.-]{1,256}$/.test(s) ? s : '';
  const url=(s,cover=false)=>{
    const domain=cover ? /\.(?:douyinpic\.com|douyinpic\.cn|byteimg\.com)$/ : /\.douyinvod\.(?:com|cn)$/;
    return mediaAddress(s,domain);
  };
  const part=x=>{
    const item={size:num(x?.size,32*2**30)};
    if (download) {
      item.fileID=key(x?.fileID);
      item.urls=(Array.isArray(x?.urls)?x.urls:[]).slice(0,3).map(s=>url(s)).filter(Boolean);
    }
    return item;
  };
  const result={state:'ok',id,title:typeof raw.title==='string'?raw.title.slice(0,240):'',
    cover:url(raw.cover,true),duration:num(raw.duration,36e8),tracks:[]};
  if (!Array.isArray(raw.tracks)) return {state:'loading'};
  for (const x of raw.tracks.slice(0,48)) {
    const width=num(x?.width,16384),height=num(x?.height,16384);
    if (!width || !height || !['h264','h265','av1','unknown'].includes(x.codec)) continue;
    const track={...part(x),width,height,codec:x.codec,bitrate:num(x.bitrate,1e9),split:x.split===true,needAudio:x.needAudio===true};
    if (track.split) {
      if (!x.audio) continue;
      track.audio=part(x.audio);
    }
    if (download && (!track.urls.length || track.split && !track.audio.urls.length)) continue;
    result.tracks.push(track);
  }
  if (!result.tracks.length) return {state:'loading'};
  // 通常一帧只有几十 KB。如地址很长，先舍弃备用线路，再按本地输入帧上限检查。
  if (download) {
    const length=()=>new TextEncoder().encode(JSON.stringify(result)).length;
    if (length()>480*1024) {
      for (const r of result.tracks) {
        r.urls.length=1;
        if (r.audio) r.audio.urls.length=1;
      }
      if (length()>480*1024) return {state:'unavailable'};
    }
  }
  return result;
}

// 在用户主动指定的推荐流，或已打开的同一作品中查找。不会枚举其他站点或改动现有页面。
async function locateDouyin(id,download,signal) {
  const inspect=async tabId=>{
    try {return douyinSummary(await inspectDouyinTab(tabId,id,download,signal),id,download);}
    catch {return {state:'loading'};}
  };
  const tabs=await chrome.tabs.query({url:douyinPermission.origins[0]});
  const hint=douyinHints.get(id);
  const match=tab=>{
    if (!tab?.url || douyinTemporary.has(tab.id) || tab.discarded) return false;
    return matchURL(tab.url,tab.id===hint);
  };
  const existing=tabs.filter(match).sort((a,b)=>Number(b.id===hint)-Number(a.id===hint) || Number(b.active)-Number(a.active));
  for (const tab of existing.slice(0,2)) {
    if (signal.aborted) return;
    const r=await inspect(tab.id);
    if (!['loading','changed'].includes(r.state)) return r;
  }
  if (signal.aborted) return;
  const url=douyinBase+id;
  const owner=await chrome.tabs.create({url,active:false});
  const tabId=owner.id;
  douyinTemporary.add(tabId);
  let muted=false;
  try {
    if (signal.aborted) return;
    if (!owner.mutedInfo?.muted) {
      await chrome.tabs.update(tabId,{muted:true});
      muted=true;
    }
    const deadline=Date.now()+18000;
    let last='loading';
    while (!signal.aborted && Date.now()<deadline) {
      const tab=await chrome.tabs.get(tabId);
      if (tab.url && tab.url!=='about:blank') {
        if (!matchURL(tab.url)) return {state:'changed'};
        const r=await inspect(tabId);
        if (signal.aborted) return;
        if (['ok','protected','preview'].includes(r.state)) return r;
        // 页面准备时可能短暂出现登录、验证或占位文案，等加载稳定再报告。
        if (r.state!=='loading') last=r.state;
      }
      await new Promise(resolve=>setTimeout(resolve,400));
    }
    return {state:last};
  } finally {
    douyinTemporary.delete(tabId);
    // 用户选中、固定或切换了页面时交还给用户。只关闭本次创建且仍停留在目标作品的后台页。
    try {
      const tab=await chrome.tabs.get(tabId);
      const same=matchURL(tab.pendingUrl||tab.url);
      if (!tab.active && !tab.pinned && same) await chrome.tabs.remove(tabId);
      else if (muted && tab.mutedInfo?.extensionId===chrome.runtime.id) await chrome.tabs.update(tabId,{muted:false});
    } catch {}
  }

  function matchURL(raw,hinted=false) {
    try {
      const u=new URL(raw);
      return u.origin===douyinOrigin && (hinted || douyinLink(u)?.id===id);
    } catch {return false;}
  }
}

async function runDouyin(job) {
  const {port,query,controller}=job;
  const {signal}=controller;
  const {id,download}=query.douyin||{};
  let result;
  try {
    if (!douyinID(id)) result={state:'invalid'};
    else if (!await chrome.permissions.contains(douyinPermission)) result={state:'permission'};
    else if (!signal.aborted) {
      result=await locateDouyin(id,download===true,signal);
      // 等待播放器时，用户可能已从另一个窗口撤销授权。
      if (!signal.aborted && !await chrome.permissions.contains(douyinPermission)) result={state:'permission'};
    }
  } catch {result={state:'error'};}
  if (!signal.aborted && native===port) {
    try {port.postMessage({action:'douyinResult',id:query.id,douyin:result||{state:'error'}});} catch {}
  }
}

function pumpDouyin() {
  while (douyinRunning<2 && douyinQueue.length) {
    const job=douyinQueue.shift();
    if (job.controller.signal.aborted) continue;
    douyinRunning++;
    runDouyin(job).finally(()=>{
      if (douyinJobs.get(job.query.id)===job) douyinJobs.delete(job.query.id);
      douyinRunning--;
      pumpDouyin();
    });
  }
}

function queryDouyin(port,query) {
  if (typeof query.id!=='string' || !/^\d{1,20}$/.test(query.id) || douyinJobs.has(query.id)) return;
  const job={port,query,controller:new AbortController()};
  douyinJobs.set(query.id,job);
  douyinQueue.push(job);
  pumpDouyin();
}

function cancelDouyin(port,id) {
  for (const [key,job] of douyinJobs) {
    if (job.port!==port || id!=null && id!==key) continue;
    job.controller.abort();
    douyinJobs.delete(key);
  }
  if (id==null) douyinHints.clear();
}
