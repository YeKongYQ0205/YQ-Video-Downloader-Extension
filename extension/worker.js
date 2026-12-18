importScripts('catalog.js');
importScripts('bili.js');
importScripts('douyin.js');
importScripts('douyin-worker.js');

// 网页返回的媒体链接必须与本地组件认可的域名和路径一致。解析前拒绝浏览器会自动修正的写法，
// 并在编码后再核对一次长度，避免超限地址占用正常的备用线路。
function mediaAddress(raw,domain) {
  if (typeof raw!=='string' || raw.length>8192 || !/^https:\/\/[a-z0-9.-]+(?::443)?\//i.test(raw) ||
      /[\s\\#\x00-\x1f\x7f]/.test(raw)) return '';
  try {
    const u=new URL(raw);
    if (u.hostname.length>253 || !/^[a-z0-9-]{1,63}(?:\.[a-z0-9-]{1,63})+$/.test(u.hostname) ||
        !domain.test(u.hostname) || u.pathname==='/' || u.href.length>8192) return '';
    return u.href;
  } catch {return '';}
}

// 只有后台持有本地通信端口。弹窗、侧边栏共享同一份状态，单个界面关闭时，
// 仍可继续检索、下载或等待 Windows 目录选择框返回。
const clients = new Set();
const clientWindows = new WeakMap();
const closingPanels = new Map();
const running = new Set(['preparing', 'downloading', 'merging', 'retrying', 'pausing', 'cancelling']);
let native = null, state = null, pending = false, badgeTimer, closeTimer;
const name = 'io.yq.video_batch';
// 下方列表限定可转发给本地组件的动作，选择、草稿、界面切换等只在后台处理。
const actions = new Set(['search', 'resolve', 'edit', 'stopResolve', 'plan', 'startSelected', 'open', 'pause', 'resume', 'retryFailed', 'resumeAll', 'page',
  'pauseItem', 'resumeItem', 'removeItem', 'cancel', 'clean', 'reset', 'choose', 'defaultFolder', 'refreshFolder']);
let picking = false, pickID = 0, draft = null, draftTimer;
let catalog = null, editor = '';
// 每个窗口只保留最新一次预检。各窗口自己的编号可以相同，本机使用单独的递增编号。
const plans = new Map();
let nextTicket=0;
let submitted = [], cleared = new Set(), handoffUntil = 0, folderUntil = 0;
// 仅接入本扩展的两种界面地址。侧边栏中的实际通信页面是带 panel 参数的内嵌页。
const allowedPages = new Set(['popup.html', 'popup.html?panel=1'].map(path=>chrome.runtime.getURL(path)));
const isPanel = port => port.sender.url===chrome.runtime.getURL('popup.html?panel=1');
const inspecting = () => ['searching','resolving'].includes(catalog?.phase);
const busy = () => clients.size || picking || pending || inspecting() || running.has(state?.status);

// 目录选择框取得焦点时，弹窗可能关闭。临时保留输入和设置页状态，
// 下次有界面读取时交还草稿，目录选择命令本身不携带这些内容。
function popupState() {
  if (state?.status !== 'idle') {
    if (!state) return state;
    const finished=state.finished?.filter(n=>!cleared.has(n)).map(n=>({link:n,title:submitted[n-1]?.title || ''}));
    // 用提交时的快照补齐尚未返回完整信息的排队项。本地任务按提交顺序从 1 编号，
    // 封面等展示数据只用于本次界面，不写入续传记录。
    const items=state.items?.map(item=>{
      const preview=submitted[item.link-1];
      if (!preview) return item;
      const card={...preview,...item};
      if (!item.format && !item.size && preview.title) card.title=preview.title;
      return card;
    });
    return {...state,finished,items};
  }
  const result = {...state, draft:editor, ...draft, catalog, choosing:picking};
  if (!picking) draft = null;
  return result;
}

// 单个界面恰好关闭时丢弃该连接，不能影响其余窗口接收进度。
function post(port, data) {
  try { port.postMessage(data); } catch { clients.delete(port); }
}
// 编辑草稿时跳过来源。选择和画质变化必须回送每个窗口，确保操作顺序一致。
function broadcast(data, except) {
  for (const port of clients) if (port !== except) post(port, data);
}

// 侧边栏关闭会让焦点回到网页，过早打开工具栏弹窗会导致它立即消失。
// 先登记同一窗口的交接，等侧边栏端口真正断开后再决定是否打开弹窗。
function returnToPopup(panel,windowId) {
  if (closingPanels.get(windowId)===panel) return;
  handoffUntil=Date.now()+5000;
  closingPanels.set(windowId,panel);
  post(panel,{status:'dismissSurface',windowId});
}
// 只有主动交接中的侧边栏断开时才尝试恢复弹窗，普通关闭只会触发空闲检查。
function surfaceClosed(port) {
  clients.delete(port);
  plans.delete(port);
  const id=clientWindows.get(port);
  if (closingPanels.get(id)===port) {
    closingPanels.delete(id);
    // 用户也可能直接点击工具栏图标。若该窗口已有接收端，保留现有弹窗。
    if (![...clients].some(c=>clientWindows.get(c)===id)) {
      chrome.action.openPopup?.({windowId:id}).catch(()=>{
        badge('!','#a54731','请点击 YQ 图标打开弹窗');
      });
    }
  }
  closeIdle();
}
// 检索结果按批次缓存在后台，重新打开时发送整个列表。逐项解析时只转发变化的行，
// 避免每解析完一项就重复复制全部标题和封面。
function updateCatalog(s) {
  if (s.phase === 'closed') {
    catalog = null;
    badge('');
    broadcast({...state, draft:editor});
    return;
  }
  if (catalog?.id !== s.id) catalog = {id:s.id, items:[], selected:[], choices:{}, round:0, revision:0};
  const prev = catalog.phase;
  const {phase, completed, total, warning, quality} = s;
  Object.assign(catalog, {phase, completed, total, warning, quality});
  // 局部解析只重置本轮涉及的行，其他行的手选画质仍对应原来的格式表。
  if (phase === 'resolving' && prev !== phase) {
    catalog.round++;
    catalog.revision++;
    const targets=s.targets ? new Set(s.targets) : null;
    for (const row of catalog.items) {
      row.resolving=!targets || targets.has(row.link);
      if (!row.resolving) continue;
      delete catalog.choices[row.link];
      row.status = 'pending';
      row.message = '';
      delete row.biliAccess;
      row.size = row.height = 0;
      delete row.options;
      delete row.preferred;
    }
  }
  for (const row of s.items || []) {
    // 不同轮次可能选择了不同画质偏好，保留生成每一行推荐值时的实际偏好。
    if (row.status==='resolved') row.probedQuality=quality || 'best';
    if (putCatalogRow(catalog,row)) catalog.revision++;
  }
  // 只有新检索的最后一块数据送达后才应用单集预选。停止解析也会回到 results，
  // 此时沿用用户手动修改的勾选，不能再次套用预选规则。
  if (phase==='results' && (prev===undefined || prev==='searching')) {
    catalog.selected=catalog.items.filter(row=>row.preselected && row.status!=='preview').map(row=>row.link);
  }
  if (prev !== phase) {
    if (inspecting()) badge('…','#ba3753', phase==='searching'?'正在检索':'正在解析');
    else badge('');
  }
  if (!clients.size || (phase==='searching' && s.items?.length)) return;
  if (prev === 'resolving' && s.items?.length) broadcast({...s,round:catalog.round,revision:catalog.revision});
  else broadcast(popupState());
}

// 单项动作按后台收到的顺序合并，整份列表只在首次打开、过期或兼容旧消息时同步。
function resync(port) {
  if (state) post(port,popupState());
  post(port,{status:'note',message:'其他窗口已更新列表或画质。请核对当前选择后再操作。'});
}
// 解析、预检和下载共用选择版本与集合校验。重新解析会重置目标行，无需携带原画质。
function matchesSelection(msg,chosen) {
  return msg.round===catalog.round && msg.revision===catalog.revision &&
    chosen.size===msg.selected.length && chosen.size===catalog.selected.length &&
    catalog.selected.every(n=>chosen.has(n) &&
      (msg.action==='resolve' || !catalog.choices[n] || catalog.choices[n]===msg.formats?.[n]));
}
function updateChoice(port,msg) {
  if (!catalog || msg.id!==catalog.id || (msg.round!=null && msg.round!==catalog.round)) return resync(port);
  const {id,round,items}=catalog;
  const {link,option,checked}=msg;
  const row=Number.isInteger(link) && items[link-1];
  if (msg.action==='format') {
    if (msg.round!==round || !Number.isInteger(option) || !row?.options?.[option-1] || row.status==='preview') return resync(port);
    catalog.choices[link]=option;
    broadcast({status:'format',id,link,option,round,revision:++catalog.revision});
    return;
  }
  if (Array.isArray(msg.selected)) {
    const chosen=new Set(msg.selected);
    catalog.selected=items.filter(r=>r.status!=='preview' && chosen.has(r.link)).map(r=>r.link);
    catalog.revision++;
    broadcast(popupState());
    return;
  }
  if (typeof checked!=='boolean') return;
  const all=msg.all===true;
  if (!all && (!row || row.status==='preview')) return resync(port);
  selectCatalog(catalog,msg);
  broadcast({status:'selection',id,round,revision:++catalog.revision,checked,...(all ? {all} : {link})});
}
// 进度帧仍全部发给界面，工具栏只写入变化的字段。先取消旧定时器，避免上一批抹掉新进度。
let lastBadge={};
function badge(text, color = '#3755cc', hint = 'YQ视频下载器') {
  clearTimeout(badgeTimer);
  if (color!==lastBadge.color) chrome.action.setBadgeBackgroundColor({color});
  if (text!==lastBadge.text) chrome.action.setBadgeText({text});
  if (hint!==lastBadge.hint) chrome.action.setTitle({title:hint});
  lastBadge={text,color,hint};
}
// 工具栏显示整批状态。仅当单项大小已知时展示百分比，真正保存成功后再显示完成标记。
function reflect(s) {
  if (s.status === 'done') {
    badge('✓', '#10765a', '下载已完成');
    badgeTimer = setTimeout(() => badge(''), 15000);
    if (s.notify) notifyCompletion(s.completed);
  } else if (s.status === 'paused') badge('Ⅱ', '#87591c', '下载已暂停');
  else if (['failed', 'cleanup'].includes(s.status)) badge('!', '#a54731', '有未完成的下载');
  else if (running.has(s.status)) {
    const pct = s.links<=1 && s.size > 0 && s.status === 'downloading' ? Math.min(99, Math.floor(s.bytes * 100 / s.size)) : null;
    badge(pct != null && Number.isFinite(pct) ? `${pct}%` : '↓', '#3657cd', '正在下载');
  } else badge('');
}
// 通知同时受本批次偏好与当前浏览器权限控制，中途撤销权限后不再尝试创建通知。
async function notifyCompletion(count) {
  try {
    if (!await chrome.permissions.contains({permissions:['notifications']})) return;
    await chrome.notifications.create({
      type:'basic', iconUrl:'icons/128.png', title:'YQ视频下载器 · 下载已完成', message:`已保存 ${count} 项`
    });
  } catch {
    // 系统可能禁止通知，工具栏徽标仍可指示完成状态。
  }
}
// 界面离开后给列表保留十分钟，方便继续筛选。无列表时只留短暂的界面交接时间。
function closeIdle() {
  clearTimeout(closeTimer);
  if (busy()) return;
  closeTimer = setTimeout(() => {
    // 定时器到期前可能重新打开弹窗或启动新工作，断开前再检查一次。
    if (busy()) return;
    const old = native; native = null; state = null;
    catalog = null; editor = ''; submitted=[]; cleared.clear();
    if (old) cancelDouyin(old);
    old?.disconnect();
  }, catalog ? 10*60*1000 : Math.max(350,Math.max(handoffUntil,folderUntil)-Date.now()));
}
// 每个浏览器配置只保存本机随机标识。读写在同一事务中完成，避免首次并发连接各自生成标识。
function profileID(incognito) {
  return new Promise((resolve,reject)=>{
    const open = indexedDB.open('YQ',1);
    let blocked = false;
    open.onerror = reject;
    open.onblocked = ()=>{blocked=true;reject();};
    open.onupgradeneeded = ()=>open.result.createObjectStore('profiles');
    open.onsuccess = ()=>{
      const db = open.result;
      try {
        if (blocked) return;
        const tx = db.transaction('profiles','readwrite');
        const store = tx.objectStore('profiles');
        const key = incognito ? 'incognito' : 'regular';
        const read = store.get(key);
        let id;
        tx.onabort = reject;
        // 必须等写入提交后才可使用，否则断开重连后可能找不到原来的任务。
        tx.oncomplete = ()=>resolve(id);
        read.onsuccess = ()=>{
          try {
            id = read.result;
            if (id === undefined) {
              id = crypto.randomUUID().replaceAll('-','');
              store.add(id,key);
            }
            if (typeof id !== 'string' || !/^[0-9a-f]{32}$/.test(id)) tx.abort();
          } catch {tx.abort();}
        };
      } catch {reject();}
      finally {db.close();}
    };
  });
}
async function replyProfile(port) {
  try {
    const incognito = chrome.extension.inIncognitoContext;
    const id = await profileID(incognito);
    if (port === native) port.postMessage({action:'profile',id,...(incognito?{incognito:true}:{})});
  } catch {
    if (port !== native) return;
    native = null;
    port.disconnect();
    state = {status:'blocked',message:'无法读取或保存当前浏览器的下载标识。请检查浏览器存储后点击「重新连接」。'};
    broadcast(state);
    closeIdle();
  }
}
// 所有界面复用当前本地进程。异步回调先核对端口，旧连接的通知不能改写新连接状态。
function connect() {
  if (native) return;
  plans.clear();
  state = null;
  const port = chrome.runtime.connectNative(name);
  native = port;
  let first = true;
  port.onMessage.addListener(s => {
    if (port !== native) return;
    // 只响应新版宿主的首帧请求，旧组件仍直接返回任务状态。标识和请求均不进入界面。
    const initial = first;
    first = false;
    if (s.status==='blocked' && s.needsProfile===true) {
      if (initial) void replyProfile(port);
      return;
    }
    // 播放查询属于本地组件的中途请求，不代表检索、解析或下载已经完成。
    if (s.status==='bili') {void replyBili(port,s);return;}
    if (s.status==='douyin') {queryDouyin(port,s);return;}
    if (s.status==='douyinCancel') {cancelDouyin(port,s.id);return;}
    // 预检无权替换目录或解锁其他动作。提交后的重复确认只交给原窗口。
    if (s.status==='plan') {
      const confirm=!!s.plan?.confirm;
      if (confirm) pending=false;
      for (const [client,entry] of plans) {
        if (entry.id!==s.ticket || entry.start!==confirm) continue;
        plans.delete(client);
        if (catalog?.id===s.id && catalog.revision===(s.revision||0) && catalog.round===(s.round||0) && !inspecting()) {
          post(client,{...s,ticket:entry.ticket,round:catalog.round,revision:catalog.revision});
        } else if (confirm) resync(client);
        break;
      }
      closeIdle();
      return;
    }
    // 只让当前目录请求的响应解除锁定。旧版组件没有 picker，仍兼容其空闲回执。
    if (s.picker && (!picking || s.picker!==pickID)) return;
    if (picking && s.status==='idle' && state?.canRefresh && s.picker!==pickID) return;
    if (picking && s.status==='note' && (s.picker===pickID || !state?.canRefresh)) {
      picking=false;
      if (clients.size) broadcast(popupState());
      else if (draft) draft.warning=s.message;
    }
    pending = false;
    if (s.status === 'catalog') {
      updateCatalog(s);
      closeIdle();
      return;
    }
    // note 只是一次性提示，不能用来覆盖当前任务状态。
    if (s.status !== 'note') {
      plans.clear();
      // 原目录升级后浏览器可能短暂沿用旧后台。只有能转发预检的后台才回传此标记。
      state = s.status==='idle' && s.canPlan ? {...s,planReady:true} : s;
      if (s.status !== 'idle') { catalog = null; editor = ''; }
      else {submitted=[];cleared.clear();}
      reflect(s);
    }
    if (picking && s.status === 'idle') {
      picking = false;
      if (clients.size) broadcast(popupState());
      else {
        if (s.warning) draft.warning = s.warning;
        draftTimer = setTimeout(() => { draft = null; }, 60000);
        // 等用户主动再次打开扩展再恢复草稿，避免选择目录后突然抢走焦点。
      }
    } else if (clients.size) broadcast(s.status === 'note' ? s : popupState());
    closeIdle();
  });
  port.onDisconnect.addListener(() => {
    // 读取运行时错误以确认事件已处理，不把可能包含本机路径或链接的诊断写入日志。
    void chrome.runtime.lastError;
    cancelDouyin(port);
    if (native !== port) return;
    if (picking) { picking = false; draft = null; }
    pending = false; native = null; catalog = null; editor = ''; submitted=[]; cleared.clear();
    if (state?.status !== 'blocked') {
      state = {status: 'offline'};
      badge('!','#a54731','请连接下载组件');
      broadcast(state);
    }
    closeIdle();
  });
}
// 同时检查端口名、扩展身份和来源页，再允许界面接入已有任务。
chrome.runtime.onConnect.addListener(port => {
  const sender=port.sender;
  if (port.name !== 'popup' || sender?.id !== chrome.runtime.id || !allowedPages.has(sender?.url) ||
      sender.origin!==undefined && sender.origin!=='chrome-extension://'+chrome.runtime.id) {
    port.disconnect(); return;
  }
  clearTimeout(closeTimer);
  clients.add(port);
  if (!native) connect();
  else if (state?.status === 'done' && clients.size===1 && Date.now()>handoffUntil) {
    // 完成页只留给正在查看这次下载的界面。稍后独立打开时回到输入页。
    native.postMessage({action:'reset'});
  } else if (state) post(port, popupState());
  port.onDisconnect.addListener(()=>surfaceClosed(port));
  port.onMessage.addListener(msg => {
    const action=msg?.action;
    // 收到新界面首屏已绘制的消息后，才关闭同一窗口里的另一种界面。
    // 这样即使直接点击工具栏图标，交接期间也不会断开本地连接或影响别的窗口。
    if (action === 'surfaceReady') {
      const id=msg.windowId;
      if (!Number.isInteger(id) || id<0 || clientWindows.has(port)) return;
      clientWindows.set(port,id);
      for (const other of clients) {
        if (clientWindows.get(other)!==id || isPanel(other)===isPanel(port)) continue;
        if (isPanel(other)) returnToPopup(other,id);
        else post(other,{status:'dismissSurface',windowId:id});
      }
      return;
    }
    if (action==='openPopup') {
      const id=clientWindows.get(port);
      if (isPanel(port) && id!=null && chrome.action.openPopup) returnToPopup(port,id);
      else post(port,{status:'note',message:'请点浏览器工具栏中的 YQ 图标打开弹窗。'});
      return;
    }
    if (action === 'reconnect') { if (!native) connect(); else if (state) post(port,popupState()); return; }
    if (action === 'handoff') {
      if (!isPanel(port)) closingPanels.delete(clientWindows.get(port));
      handoffUntil=Date.now()+5000;
      return;
    }
    // 输入框内容只在空闲编辑时同步，不让过期的输入事件覆盖检索结果。
    if (action === 'douyinTab') {rememberDouyinTab(msg);return;}
    if (action === 'editor') {
      if (state?.status==='idle' && !catalog && typeof msg.value==='string') {
        editor=msg.value.slice(0,100000);
        broadcast({status:'editor',value:editor},port);
      }
      return;
    }
    // 清空已完成只影响界面记录，不向本地组件发出删除成品文件的指令。
    if (action === 'clearDone') {
      if (state?.status==='done') {
        native?.postMessage({action:'reset'});
      } else if (state?.finished?.length) {
        for (const n of state.finished) {cleared.add(n);submitted[n-1]=null;}
        broadcast(popupState());
      }
      return;
    }
    // 画质和勾选都与检索编号绑定，过期窗口发来的旧选择不能套到新列表上。
    if (action==='format' || action==='selection') return updateChoice(port,msg);
    // 等宿主确认任务状态后再接收命令，避免旧界面的操作抢在浏览器标识之前发出。
    if (!actions.has(action) || !native || !state || state.status==='blocked' || picking) return;
    if (action==='refreshFolder') {
      if (state.status==='idle' && state.canRefresh && !pending && !inspecting()) {
        native.postMessage({action,folder:state.folder});
      }
      return;
    }
    if ((action==='choose' || action==='defaultFolder') && (pending || inspecting() || state.status!=='idle' || !state.canChoose)) {
      post(port,{status:'note',message:'请等待检索、解析或下载完成后更改保存位置。'});
      return;
    }
    // 资源管理器打开时弹窗可能立即收起。给本地窗口定位留出时间，不改变完成页的交接判断。
    if (action === 'open') folderUntil = Date.now()+2500;
    if (action==='resolve') {
      if (!catalog || catalog.id!==msg.id || pending || inspecting()) return resync(port);
      if (msg.selected!==undefined && (!Array.isArray(msg.selected) || !msg.selected.length ||
          !matchesSelection(msg,new Set(msg.selected)))) return resync(port);
    }
    // 提交前再次阻止已识别的试看项。按列表原顺序提取预览信息，与本地下载项编号保持一致。
    if (action==='startSelected' || action==='plan') {
      const preview=action==='plan';
      if (preview && !state.canPlan) return;
      if (!catalog || catalog.id!==msg.id || !Array.isArray(msg.selected) || pending || inspecting()) {
        if (preview) return;
        return resync(port);
      }
      if (msg.selected.some(n=>catalog.items[n-1]?.status==='preview')) {
        post(port,{status:'note',message:'仅可试看的视频不能作为正片下载，请重新选择。'});
        return;
      }
      const chosen=new Set(msg.selected);
      if (msg.revision!=null && !matchesSelection(msg,chosen)) {
        if (preview) return;
        return resync(port);
      }
      if (state.canPlan) {
        plans.set(port,{id:++nextTicket,ticket:msg.ticket,start:!preview});
        msg={...msg,ticket:nextTicket};
      }
      if (preview) { native.postMessage(msg); return; }
      const skip=new Set(msg.repeat==='skip' && Array.isArray(msg.duplicates) ? msg.duplicates : []);
      submitted=catalog.items.filter(row=>chosen.has(row.link) && !skip.has(row.link))
        .map(({title,thumbnail,duration,format})=>({title,thumbnail,duration,format}));
      cleared.clear();
    }
    // 旧版本组件不认识检索消息，先校验它宣告的能力，避免操作后一直等待回复。
    if (action === 'search') {
      if (!state?.canSearch) {
        post(port, {status:'note', message:'请更新配套的 Windows 本地组件后重新加载扩展。'});
        return;
      }
      editor = String(msg.draft || '').slice(0,100000);
      pending = true;
      native.postMessage({action,urls:msg.urls,concurrency:msg.concurrency,biliClient:true,douyinClient:true});
      return;
    }
    // 系统窗口打开期间只接收一次选目录请求，并向所有界面同步禁用状态。
    if (action === 'choose') {
      clearTimeout(draftTimer);
      draft = {draft:typeof msg.draft === 'string' ? msg.draft.slice(0,100000) : '', restoreSettings:!!msg.restoreSettings};
      picking = true;
      broadcast(popupState());
      native.postMessage({action,picker:++pickID});
      return;
    }
    // 这些动作会切换本地状态，收到下一帧回复前不能按空闲状态释放连接。
    if (['resolve','edit','stopResolve','startSelected','resume','retryFailed','resumeAll','cancel','clean','defaultFolder'].includes(action)) pending = true;
    native.postMessage({...msg,biliClient:true,douyinClient:true});
  });
});
