'use strict';
// 弹窗和侧边栏共用这套渲染逻辑。外部标题、地址提示等文本统一作为纯文本写入界面。
const $ = id => document.getElementById(id);
// 本地组件有具体报错时优先显示，普通断连时恢复页面原有的重连指引。
const reconnectHelp = $('instructions').textContent;
const show = (id,yes) => { const el=$(id); if (el.hidden!==!yes) el.hidden=!yes; };
const text = (id,s) => { const el=$(id), value=s || ''; if (el.textContent!==value) el.textContent=value; };
const labels = {
  preparing:'正在解析链接', downloading:'正在下载', merging:'正在处理视频', retrying:'正在重试',
  paused:'已暂停', queued:'等待下载', failed:'下载未完成', pausing:'正在暂停', cancelling:'正在取消', cleanup:'等待清理'
};
// state 是最近一次收到的完整状态。confirmation 存放等待确认取消的批次编号，防止误操作下一批。
let state = {}, confirmation = null, port;
let previousScroll=0;
let settingsOpen=false;
const prefs={concurrency:5,quality:'best',theme:'dark',notify:false,naming:''};
const biliPermission={origins:['https://api.bilibili.com/*']};
// 直接在点击事件中发起请求。关闭授权框、拒绝或操作失败后，仍按浏览器最终记录校准开关。
async function changePermission(id,scope,enable,request=scope) {
  const input=$(id);
  input.disabled=true;
  try {
    if (enable) await chrome.permissions.request(request);
    else await chrome.permissions.remove(scope);
  } catch {}
  let granted=false;
  try {granted=await chrome.permissions.contains(scope);} catch {}
  input.checked=granted;
  input.disabled=false;
  return granted;
}
async function setBiliPermission(enable) {
  const granted=await changePermission('biliLogin',biliPermission,enable);
  // 本地偏好只记录是否沿用游客模式，不保存会话或账号标识。
  saveOption('biliGuest',!granted);
  if (granted!==enable) note(enable?'未授权，将使用 bilibili 游客画质。可在设置中重新授权。':'未能关闭 bilibili 访问权限，请检查浏览器设置。');
  else if (settingsOpen) note(granted?'已授权，请返回并重新解析 bilibili 视频。':'已改用游客画质，请重新解析。',true);
}
// 访问抖音只用于读取指定页面的播放器。授权状态以浏览器记录为准，不写入偏好。
async function setDouyinPermission(enable,includeBili=false) {
  const request=includeBili ? {...douyinPermission,origins:[...douyinPermission.origins,...biliPermission.origins]} : douyinPermission;
  const granted=await changePermission('douyinAccess',douyinPermission,enable,request);
  if (includeBili) {
    try {$('biliLogin').checked=await chrome.permissions.contains(biliPermission);} catch {}
  }
  if (granted!==enable) note(enable?'需要授权访问 www.douyin.com 才能读取视频。可在设置中开启。':'未能关闭抖音访问权限，请检查浏览器设置。');
  else if (settingsOpen) note(granted?'已允许读取抖音视频。':'已关闭抖音网页访问。',true);
  return granted;
}
const systemLight=matchMedia('(prefers-color-scheme: light)');
// 跟随系统时依据当前配色方案显示，偏好中仍保留 system，方便系统切换时自动响应。
function applyTheme() {
  const theme=prefs.theme==='system' ? (systemLight.matches?'light':'dark') : prefs.theme;
  document.documentElement.dataset.theme=theme;
}
// 切换操作含义时同时更新按钮图标与无障碍名称，使键盘和读屏用户得到相同提示。
function setTool(id,label,icon) {
  const button=$(id);
  button.setAttribute('aria-label',label);
  button.querySelector('use').setAttribute('href','#'+icon);
}
// 将偏好一次性同步到实际控件，避免设置页和结果列表使用不同的默认画质。
function syncOptions() {
  applyTheme();
  $('concurrency').value=prefs.concurrency;
  $('notify').checked=prefs.notify;
  for (const radio of document.querySelectorAll('input[type=radio]')) radio.checked=radio.value===prefs[radio.name];
}
// 浏览器拒绝写入本地存储时仍保留本次选择，并提示用户设置的有效范围。
function saveOption(key,value) {
  prefs[key]=value;
  syncOptions();
  try {localStorage.setItem('preferences',JSON.stringify(prefs));}
  catch {note('设置仅对本次弹窗有效，无法写入浏览器。');}
}
// 逐字段校验已保存的值。旧版本缺失字段或存储损坏时，其他有效设置仍可使用。
function loadPreferences() {
  try {
    const p=JSON.parse(localStorage.getItem('preferences')) || {};
    if (Number.isInteger(p.concurrency) && p.concurrency>=1 && p.concurrency<=8) prefs.concurrency=p.concurrency;
    if (['best','1080','720'].includes(p.quality)) prefs.quality=p.quality;
    if (['system','dark','light'].includes(p.theme)) prefs.theme=p.theme;
    prefs.notify=p.notify===true;
    prefs.biliGuest=p.biliGuest===true;
    prefs.naming=typeof p.naming==='string' && validNaming(p.naming.trim()) ? p.naming.trim() : '';
  } catch {}
  $('naming').value=prefs.naming;
  displayNaming();
  syncOptions();
}
// 每次打开都重新核对站点和通知权限，兼容用户直接在浏览器设置中撤销授权。
function initOptions() {
  loadPreferences();
  chrome.permissions.contains(biliPermission).then(granted=>{$('biliLogin').checked=granted;}).catch(()=>{});
  $('biliLogin').onchange=e=>setBiliPermission(e.target.checked);
  chrome.permissions.contains(douyinPermission).then(granted=>{$('douyinAccess').checked=granted;}).catch(()=>{});
  $('douyinAccess').onchange=e=>setDouyinPermission(e.target.checked);
  text('release','v'+chrome.runtime.getManifest().version);
  systemLight.addEventListener('change',applyTheme);
  if (prefs.notify) chrome.permissions.contains({permissions:['notifications']}).then(granted=>{
    if (!granted) saveOption('notify',false);
  });
}
// 从长列表进入设置时保留滚动位置，返回后恢复原来的视野和键盘焦点。
function setSettings(open) {
  const main=document.querySelector('main');
  if (open) {
    $('naming').value=prefs.naming;
    displayNaming();
  }
  if (open) previousScroll=main.scrollTop;
  settingsOpen=open;
  note('');render(state);
  main.scrollTop=open ? 0 : previousScroll;
  $(open?'back':'settings').focus();
  if (open) refreshFolder();
}
// 临时提示复用一个区域，传空内容即可隐藏，不改变当前检索或下载状态。
function note(msg, ok = false) {
  text('note',msg); show('note',!!msg); $('note').className = ok ? 'ok' : '';
}
// 字节数按 1024 换算。未知大小留空，由相应的界面决定显示提示还是不定进度条。
function size(n) {
  if (!n) return '';
  const units = ['B','KB','MB','GB','TB']; let i=0;
  while(n>=1024 && i<4) { n/=1024; i++; }
  return `${+n.toFixed(n<10?1:0)} ${units[i]}`;
}
// 短片只显示分秒，一小时及以上补上小时。下载剩余时间也沿用此格式。
function time(s) {
  const parts = [Math.floor(s/60)%60, s%60];
  if (s>=3600) parts.unshift(Math.floor(s/3600));
  return parts.map(n=>String(n).padStart(2,'0')).join(':');
}
// 从分享文案中提取 HTTP(S) 链接，移除句尾标点，再用标准化地址去重并保留首次出现的顺序。
function parse(input) {
  // 只有分隔符紧接下一条协议头时才拆分。中文标点也可能是路径、标题参数的一部分。
  const found = input.replace(/[,，。；、;！？](?=https?:\/\/)/ig,' ').match(/https?:\/\/[^\s<>"'“”‘’【】]+/ig) || [];
  const urls = new Set(); let lists=0, page='', duplicates=0, bili=false, dy=false;
  for (let link of found) {
    // 兼容移动端将「复制此链接」紧贴短码的文案，不截断其他网站的中文路径。
    link=link.replace(/^(https?:\/\/v\.douyin\.com\/[a-z\d_-]{1,64}\/?)(?:复制|打开|长按|点击)[\s\S]*$/i,'$1');
    // 标题参数或文件名本身也可能包含“打开”“下载”等词，只裁剪明确的尾随操作提示。
    // 只扫描最后一个分隔符之后的文本，避免长串标点导致正则从每个位置反复回溯。
    if (/[。，；、！？]/.test(link) && !/[?#]/.test(link)) {
      const start=1+Math.max(link.lastIndexOf('/'),link.lastIndexOf('.'),link.lastIndexOf('&'),link.lastIndexOf('='));
      const prompt=link.slice(start).search(/[。，；、！？](?:请|复制|打开|长按|点击|分享|查看|下载)/);
      if (prompt>=0) link=link.slice(0,start+prompt);
    }
    // 外层括号是文案的一部分，路径中的成对括号和 IPv6 方括号则保留。
    let ascii=0, wide=0, square=0;
    for (let i=0;i<link.length;i++) {
      const ch=link[i];
      if (ch==='(') ascii++;
      if (ch==='（') wide++;
      if (ch==='[') square++;
      if ((ch===')' && --ascii<0) || (ch==='）' && --wide<0) || (ch===']' && --square<0)) {
        link=link.slice(0,i);break;
      }
    }
    let end=link.length;
    while (end && '.,;。，；、！？'.includes(link[end-1])) end--;
    link=link.slice(0,end);
    if (/[\\\x00-\x1f\x7f]/.test(link)) return {error:'链接中含有无效分隔符或控制字符。'};
    let u;
    try { u=new URL(link); } catch { return {error:'链接格式不正确，请检查后重试。'}; }
    if (u.hostname.length>253) return {error:'链接的主机名过长，请检查后重试。'};
    if (u.username || u.password || !u.hostname || u.href.length > 8192) return {error:'请使用不含账号密码且长度不超过 8192 的链接。'};
    const video=douyinLink(u);
    if (video?.error) return video;
    const url=video?.url || u.href;
    if (urls.has(url)) {duplicates++;continue;}
    urls.add(url);
    if (urls.size>50) return {error:'一次最多检索 50 个链接，请分批粘贴。'};
    // 规范化后的抖音作品和短链均不含列表参数。授权提示和提交复用本次识别结果。
    if (video) {dy=true;continue;}
    // 只对 bilibili 番剧或投稿页触发授权提示。实际可选权限仅覆盖 API 域名。
    bili ||= !u.port && /^(?:(?:www|m)\.)?bilibili\.com$/.test(u.hostname) &&
      /^\/(?:bangumi\/play\/(?:ss|ep)[1-9]\d*|video\/(?:BV[A-Za-z0-9]{10}|av[1-9]\d*))\/?$/.test(u.pathname);
    // 这里只生成页码和列表提示，具体能展开哪些条目由本地检索结果决定。
    const p=u.searchParams.get('page');
    if (/^[1-9]\d{0,6}$/.test(p)) page=p;
    else if (u.searchParams.has('list') || /\/(?:channels?|users?|model|pornstar|playlists?|collections?|albums?)(?:\/|$)|\/@[^/]+/i.test(u.pathname)) lists++;
  }
  if (!urls.size) return {error:'请粘贴以 http:// 或 https:// 开头的链接。'};
  const count=urls.size;
  const hint=lists ? `已识别 ${count} 个链接 · 含 ${lists} 个列表` : count===1 && page ? `将检索第 ${page} 页` :
    `已识别 ${count} 个链接`+(duplicates ? ` · 已合并 ${duplicates} 条重复链接` : '');
  return {urls:[...urls],hint,bili,dy};
}
// 输入时同步提示链接数量和授权状态。空输入在初次打开时不标红，直接提交才提示缺少链接。
function preview(submitting=false) {
  const raw=$('links').value.trim();
  const p=parse(raw);
  const invalid=!!p.error && (!!raw || submitting);
  const auth=p.bili && !$('biliLogin').checked;
  const dy=p.dy && !$('douyinAccess').checked;
  text('hint',invalid ? p.error : dy ? '首次检索将申请访问抖音网页' : auth ? (prefs.biliGuest?'bilibili 游客模式 · 可在设置中授权':'首次检索将申请使用 bilibili 登录状态') : p.hint || '最多 50 个链接');
  $('hint').classList.toggle('invalid',invalid);
  $('links').setAttribute('aria-invalid',String(invalid));
  show('clear',!!raw);
  note('');
  return p;
}

// 复用模板上的结构和无障碍属性。显示编号从 1 开始，与后台的 link 一致。
function videoRow(template,link) {
  const row=$(template).content.firstElementChild.cloneNode(true);
  row.querySelector('.itemNo').textContent=String(link).padStart(2,'0');
  return row;
}
// 封面由网页提供且会自动加载。按浏览器规范化后的主机判断，排除 IP 字面量、单标签主机和本地域名。
// 这条限制不影响用户自己提交的下载链接。
function coverURL(raw) {
  if (typeof raw!=='string' || raw.length>2048 || !raw.startsWith('https://') || /[\s\\\x00-\x1f\x7f]/.test(raw)) return '';
  try {
    const u=new URL(raw);
    const host=u.hostname.replace(/\.$/,'');
    if (u.username || u.password || u.href.length>2048 || host.length>253 || !host.includes('.') ||
        host.startsWith('[') || /^[\d.]+$/.test(host) || /(?:^|\.)(?:localhost|local|internal|lan|home\.arpa)$/.test(host)) return '';
    return u.href;
  } catch {return '';}
}
// 只在封面地址变化时更换图片。加载失败时隐藏图片，保留编号、标题等识别信息。
function fillVideo(row,item) {
  const image=row.querySelector('img');
  const url=coverURL(item.thumbnail);
  if ((image.getAttribute('src') || '')!==url) {
    image.hidden=true;
    image.onload=()=>{image.hidden=false;};
    image.onerror=()=>{image.hidden=true;};
    if (url) image.src=url; else image.removeAttribute('src');
  }
  const title=row.querySelector('.title');
  title.textContent=title.title=item.title || `视频 ${item.link}`;
  const duration=item.duration || '';
  row.querySelector('.duration').textContent=/^\d{1,7}$/.test(duration) ? time(Number(duration)) :
    duration.replace(/^(\d):(?=\d\d$)/,'0$1:');
  const format=row.querySelector('.format');
  format.dataset.type=format.textContent=item.format || '';
  return title.textContent;
}

// 按实际渲染过的卡片比较，避免在设置页停留期间跳过进度。移出列表后不再保留该行。
const transferFrames=new WeakMap();
function renderItems(items,keepPlace=false) {
  const list=$('items');
  show('items',items.length>0);
  const changed=list.childElementCount!==items.length || items.some((item,i)=>Number(list.children[i].dataset.link)!==item.link);
  // 上方项目完成时跟随首个仍可见的编号，速度等常规变化不用测量列表高度。
  let rows,main,anchor,offset;
  if (changed) {
    rows=new Map([...list.children].map(el=>[Number(el.dataset.link),el]));
    const keep=new Set(items.map(item=>item.link));
    main=document.querySelector('main');
    if (keepPlace && items.length && main.scrollTop>0) {
      const top=main.getBoundingClientRect().top;
      for (const [link,row] of rows) {
        if (!keep.has(link)) continue;
        const box=row.getBoundingClientRect();
        if (box.bottom>top) {anchor=row; offset=box.top; break;}
      }
    }
    for (const [link,row] of rows) if (!keep.has(link)) row.remove();
  }
  items.forEach((item,i)=>{
    let row=changed ? rows.get(item.link) : list.children[i];
    if (!row) {
      row=videoRow('transfer',item.link);
      row.dataset.link=item.link;
      const more=row.querySelector('.details');
      more.setAttribute('aria-label',`视频 ${item.link} 更多操作`);
      more.onclick=()=>showItemActions(row,more);
      row.querySelector('.track').setAttribute('aria-label',`视频 ${item.link} 传输进度`);
    }
    if (list.children[i]!==row) list.insertBefore(row,list.children[i] || null);
    const button=row.querySelector('.itemToggle');
    // 按钮在发出指令后会临时禁用，即使下一帧数据相同也要按回执解除。
    const disabled=!!confirmation || item.status==='pausing';
    if (button.disabled!==disabled) button.disabled=disabled;
    const old=transferFrames.get(row);
    const sameVideo=old && old.title===item.title && old.format===item.format &&
      old.thumbnail===item.thumbnail && old.duration===item.duration;
    if (sameVideo && old.status===item.status && old.message===item.message &&
        old.bytes===item.bytes && old.size===item.size && old.speed===item.speed && old.eta===item.eta) return;
    transferFrames.set(row,item);
    const title=sameVideo ? row.querySelector('.title').textContent : fillVideo(row,item);
    const track=row.querySelector('.track');
    // 失败和暂停都可以继续。传输字节数即使已达到预计大小，也要等合并和落盘成功才能算完成。
    const paused=['paused','failed'].includes(item.status);
    const known=item.size>0 && (item.status==='downloading' || item.status==='paused');
    row.dataset.status=item.status;
    const issue=row.querySelector('.itemIssue');
    issue.hidden=item.status!=='failed' || !item.message;
    issue.textContent=issue.hidden ? '' : item.message;
    const pct=known ? Math.min(99,Math.floor((item.bytes||0)*100/item.size)) : 0;
    if (known) track.setAttribute('aria-valuenow',pct); else track.removeAttribute('aria-valuenow');
    track.title=[size(item.bytes),size(item.size)].filter(Boolean).join(' / ');
    if (item.eta) track.title+=' · 剩余 '+time(item.eta);
    row.querySelector('.itemDetails').textContent=[title,labels[item.status],track.title,item.message].filter(Boolean).join(' · ');
    track.classList.toggle('started',pct>=6);
    track.classList.toggle('nearlyDone',pct>70);
    row.querySelector('.fill').style.width=pct+'%';
    const switching=item.status==='retrying' && item.message?.includes('备用线路');
    row.querySelector('.stat').textContent=switching?'切换线路':item.status==='failed'?'下载失败':paused?'已暂停':known?pct+'%':labels[item.status];
    row.querySelector('.rate').textContent=paused ? known?pct+'%':'' : item.speed ? size(item.speed)+'/s' : '—';
    if (old && old.status===item.status) return;
    const action=item.status==='failed'?'重试':paused?'恢复':'暂停';
    button.setAttribute('aria-label',`${action}视频 ${item.link}`);
    button.querySelector('span').textContent=action;
    button.querySelector('use').setAttribute('href',paused?'#arrow':'#pause');
    button.onclick=()=>{
      button.disabled=true;
      send(paused?'resumeItem':'pauseItem',{link:item.link});
    };
  });
  if (anchor) main.scrollTop+=anchor.getBoundingClientRect().top-offset;
  if (menuBox===$('itemMenu') && !menuAnchor?.isConnected) closeMenu();
}

// 每次只改变页码和余量，不随下载进度重复创建下拉选项，避免丢失键盘焦点。
function renderPages(s,visible) {
  const pages=visible && s.pages>1 && s.pageSize>0;
  show('queuePages',pages);
  if (!pages) return false;
  const select=$('queuePage');
  const key=[s.pages,s.pageSize,s.waiting].join('/');
  if (key!==select.dataset.range) {
    select.replaceChildren(...Array.from({length:s.pages},(_,i)=>{
      const start=i*s.pageSize+1, end=Math.min(s.waiting,start+s.pageSize-1);
      return new Option(start===end ? String(start) : start+'–'+end,String(i+1));
    }));
    select.dataset.range=key;
  }
  select.value=String(s.page);
  $('prevPage').disabled=s.page<=1;
  $('nextPage').disabled=s.page>=s.pages;
  text('queueCount','/ '+s.waiting+' 项');
  return true;
}
// 全选支持未选、部分勾选和全选三种状态。分母只统计可选视频，解析期间禁止提交。
function updateSelection(c) {
  const count=c.selected.length, total=c.items.length-c.previews;
  $('all').disabled=!total;
  $('all').checked=total>0 && count===total;
  $('all').indeterminate=count>0 && count<total;
  text('selectedCount',`${count} / ${total}`);
  $('selectedCount').classList.toggle('wide',total>99);
  $('selectedCount').title=`已选 ${count} 个视频，可选 ${total} 个`;
  $('download').disabled=!count || c.phase==='resolving' || !!state.choosing;
  updateActions(c);
  $('download').title=count ? `下载已勾选的 ${count} 个视频` : '请先勾选视频';
}

// 两个界面可能几乎同时勾选。后台合并单项变化，双方按回执顺序只更新对应行。
function receiveChoice(s) {
  const c=state.catalog;
  if (!c || c.id!==s.id || c.round!==s.round || s.revision<=c.revision) return;
  c.revision=s.revision;
  if (settingsOpen) c.renderedQuality=null;
  if (s.status==='format') {
    applyChoice(s.link,s.option,false);
    schedulePlan(c);
    return;
  }
  selectCatalog(c,s);
  if (settingsOpen) return;
  if (s.all) {
    for (const input of $('videos').querySelectorAll('.pick')) input.checked=s.checked && !input.disabled;
  } else {
    const row=$('videos').children[s.link-1];
    if (row) row.querySelector('.pick').checked=s.checked;
  }
  updateSelection(c);
}

// 试看项保留在结果中展示原因，复选框同时取消勾选并禁用。
function fillResult(row,item,c) {
  fillVideo(row,item);
  displayFormat(row,item,c);
  const checkbox=row.querySelector('input');
  checkbox.disabled=item.status==='preview';
  if (checkbox.disabled) checkbox.checked=false;
  checkbox.setAttribute('aria-label',`选择视频 ${item.link}，${item.title || item.source}`+(checkbox.disabled?'，仅可试看':''));
}

// 首次绘制时统计全表。逐项解析只扣除旧行、加入新行，避免每条回执重新遍历整个列表。
function countResult(c,item,delta) {
  if (item.status==='preview') c.previews+=delta;
  const key=item.biliAccess;
  if (!key) return;
  const n=(c.accessCounts.get(key)||0)+delta;
  if (n) c.accessCounts.set(key,n);
  else c.accessCounts.delete(key);
}

// 列表可能混合多站点，优先提示登录识别异常。解析结束时才统计失败项。
function updateResultsHeader(c,selectionChanged=true) {
  const busy=c.phase==='resolving';
  const count=c.items.length;
  const failed=c.phase==='resolved' ? c.items.filter(item=>item.status==='error').length : 0;
  const {previews,accessCounts:counts}=c;
  const access=counts.has('mismatch')?'mismatch':counts.keys().next().value;
  let mode={login:'bilibili 已登录',guest:'bilibili 未登录，当前为游客画质',public:'bilibili 未授权，当前为游客画质',unknown:'bilibili 登录状态未确认',mismatch:'播放请求未识别到 bilibili 登录状态'}[access];
  const guest=(counts.get('guest')||0)+(counts.get('public')||0);
  if (counts.size>1 && access!=='mismatch') {
    const groups=[['已登录',counts.get('login')],['游客画质',guest],['状态未确认',counts.get('unknown')]];
    mode='bilibili '+groups.filter(([,n])=>n).map(([label,n])=>label+' '+n+' 项').join('，');
  }
  const details=[mode,previews?`${previews} 项仅可试看，已跳过`:''].filter(Boolean);
  if (previews || guest) details.push(counts.has('public')?'请在设置中授权后重新解析。':'请确认账号观看权限后重新解析。');
  text('biliSummary',details.join(' · '));
  show('biliSummary',details.length);
  $('biliSummary').classList.toggle('limited',!!previews || !!guest || access==='mismatch');
  text('resultCount',busy ? `解析中 ${c.completed} / ${c.total}` :
    failed ? `共 ${count} 个 · ${failed} 个解析失败` : `共 ${count} 个视频`);
  if (!busy || selectionChanged) updateSelection(c);
}

// 检索阶段显示进度，收到完整目录后才生成卡片。关闭结果时清掉目录编号，避免下一次复用旧行。
function renderResults(c) {
  const list=$('videos');
  const searching=c?.phase==='searching';
  const ready=c && !searching && c.items.length>0;
  if (!ready || settingsOpen) clearReview();
  show('results',c && !settingsOpen);
  show('selection',ready && !settingsOpen);
  show('resultCount',ready);
  show('searching',searching);
  show('empty',c && !searching && !ready);
  show('searchWarning',ready && c.warning);
  if (!c) {
    if (list.childElementCount) list.replaceChildren();
    delete list.dataset.catalog;
    return;
  }
  if (settingsOpen) return;
  if (searching) {
    text('searchStatus',c.total>1 ? `正在检索链接 ${c.completed} / ${c.total}` : '正在检索视频');
    if (c.completed>0) $('searchProgress').value=c.completed/c.total;
    else $('searchProgress').removeAttribute('value');
    return;
  }
  text(ready?'searchWarning':'emptyText',c.warning || (ready?'':'请检查链接后重试。'));
  if (!ready) return;
  // 同一检索批次只创建一次列表结构，后续更新沿用已有的滚动容器和选项行。
  const firstRender=list.dataset.catalog!==c.id || list.childElementCount!==c.items.length;
  if (firstRender) {
    list.replaceChildren(...c.items.map(({link})=>{
      const row=videoRow('resultRow',link);
      row.querySelector('input').value=link;
      return row;
    }));
    list.dataset.catalog=c.id;
  }
  // 设置页原样返回和普通提示沿用现有卡片。新的目录快照、画质改变和隐藏期间的回执会重新填充。
  let current=-1;
  if (firstRender || c.renderedQuality!==prefs.quality) {
    const selected=new Set(c.selected);
    c.accessCounts=new Map();
    c.previews=0;
    c.items.forEach((item,i)=>{
      const row=list.children[i];
      const checked=selected.has(item.link);
      row.querySelector('input').checked=checked;
      if (current<0 && checked && item.preselected) current=i;
      countResult(c,item,1);
      fillResult(row,item,c);
    });
    c.renderedQuality=prefs.quality;
  }
  updateResultsHeader(c);
  // 单集链接首次展示时定位到仍被勾选的首个预选项，后续状态刷新不干扰用户滚动。
  if (firstRender && c.phase==='results' && current>=0) list.children[current].scrollIntoView({block:'center'});
}

// 增量结果按目录编号和行号落到对应位置。设置页打开时先更新数据，返回再重绘列表。
function receiveResolution(s) {
  const c=state.catalog;
  if (!c || c.id!==s.id || c.round!==s.round || s.revision<c.revision) return;
  c.revision=s.revision;
  c.completed=s.completed;
  c.phase=s.phase;
  const previews=c.previews, selected=c.selected.length;
  for (const item of s.items) {
    if (!settingsOpen) {
      countResult(c,c.items[item.link-1],-1);
      countResult(c,item,1);
      fillResult($('videos').children[item.link-1],item,c);
    }
    putCatalogRow(c,item);
  }
  if (settingsOpen) {
    c.renderedQuality=null;
    if (c.phase==='resolved') $('choose').disabled=$('defaultFolder').disabled=!!state.choosing;
    return;
  }
  updateResultsHeader(c,c.previews!==previews || c.selected.length!==selected);
}

// 先分派编辑、画质、解析增量和提示消息。只有完整快照才接替当前页面状态。
function render(s) {
  // 只更新磁盘上的扩展和宿主时，已缓存的后台可能仍会忽略预检、勾选或命名字段。
  if (s.status==='idle' && s.canPlan && !s.planReady) {
    s={status:'blocked',reloadRequired:true,
      message:'浏览器仍在使用旧版后台。请打开扩展管理页，确认开发者模式已开启，找到 YQ视频下载器并点击「重新加载」，再打开 YQ。'};
  }
  if (s.status==='plan') {receivePlan(s);return;}
  if (s.status==='editor') {
    if (state.status==='idle' && !state.catalog) {$('links').value=s.value;preview();}
    return;
  }
  if (s.status==='format' || s.status==='selection') {receiveChoice(s);return;}
  if (s.status==='catalog') {receiveResolution(s);return;}
  if (s.status==='note') {
    render(state);
    note(s.message);
    $('note').scrollIntoView({block:'nearest'});
    return;
  }
  // 根据空闲、检索、下载、完成或断线状态切换界面。与当前任务不匹配的取消确认立即作废。
  const prev=state;
  state=s;
  const k=s.status, live=Object.hasOwn(labels,k), idle=k==='idle', done=k==='done';
  const offline=k==='offline'||k==='blocked';
  const catalog=idle ? s.catalog : null;
  const inspecting=['searching','resolving'].includes(catalog?.phase);
  if (!idle && !live && (!done || prev.status!=='done')) settingsOpen=false;
  else if (s!==prev && s.restoreSettings) settingsOpen=true;
  const composing=idle && !catalog && !settingsOpen;
  if (!live || s.id!==confirmation || ['pausing','cancelling','cleanup'].includes(k)) confirmation=null;
  document.body.classList.toggle('settings',settingsOpen);
  document.body.classList.toggle('compact',composing || offline || (done && !settingsOpen));
  document.body.classList.toggle('browsing',!!catalog && !settingsOpen);
  const main=document.querySelector('main');
  const sameBatch=live && prev.id===s.id && !!s.id && (!prev.page || !s.page || prev.page===s.page);
  if ((!sameBatch && (prev.status!==k || live)) || prev.catalog?.id!==catalog?.id) main.scrollTop=0;
  show('homeHeader',!settingsOpen);
  for (const id of ['settingsHeader','preferences','themes','version','folderSlot']) show(id,settingsOpen);
  document.querySelector('h1').textContent=catalog?'检索结果':'YQ视频下载器';
  show('edit',catalog);
  show('connection',!catalog);
  text('connection',offline?'未连接':'已连接');
  $('connection').className=offline?'off':'ok';
  show('setup',offline);
  show('compose',composing);
  for (const id of ['toolbar','settings']) show(id,live || idle || done);
  show('panelWelcome',inPanel && composing);
  showCompleted(s);
  if ((menuBox===$('qualityMenu') && (!catalog || prev.catalog?.id!==catalog.id || prev.catalog?.phase!==catalog.phase)) || settingsOpen) closeMenu();
  if (deleting && (deleting.id!==s.id || !s.items?.some(item=>item.link===deleting.link))) $('removeDialog').close();
  show('nextBatch',settingsOpen && live);
  show('batchSummary',live);
  const recover=live && k==='failed' && s.failed>0 && (s.paused>0 || s.failed>1) && !confirmation;
  show('recovery',recover && !settingsOpen);
  show('resumeAll',s.paused>0);
  for (const id of ['live','controls']) show(id,live && !settingsOpen && !confirmation);
  for (const id of ['receipt','again']) show(id,done && !settingsOpen);
  show('location',settingsOpen && s.folder);
  show('folderActions',idle && s.canChoose);
  show('defaultFolder',idle && s.custom);
  show('confirm',!!confirmation && !settingsOpen);
  for (const id of ['start','directory','links','addTab','settings','openFolder','showPanel','clearDone','back','clear','edit']) {
    $(id).disabled=!!s.choosing;
  }
  $('choose').disabled=$('defaultFolder').disabled=!!s.choosing || inspecting;
  $('preferences').inert=$('themes').inert=!!s.choosing;
  $('reconnect').disabled=false;
  const resultsBar=catalog && catalog.phase!=='searching' && catalog.items.length;
  document.querySelector('footer').hidden=!(settingsOpen || live || done || resultsBar || (inPanel && composing));
  const paged=renderPages(s,live && !settingsOpen && !confirmation && !['pausing','cancelling','cleanup'].includes(k));
  document.querySelector('.signature').hidden=paged || (!!catalog && !settingsOpen);
  if (!settingsOpen && (!idle || prev.status!==k || catalog)) note('');
  if (!live) renderItems([]);
  renderResults(catalog);
  if (offline) {
    show('reconnect',!s.reloadRequired);
    text('setupTitle',s.reloadRequired?'请重新加载扩展':k==='blocked'?'组件暂不可用':'连接本地组件');
    text('instructions',s.message || reconnectHelp);
    return;
  }
  if (s.folder) {
    text('path',s.folder);
    $('directory').title=`打开保存位置：${s.folder}`;
    $('directory').setAttribute('aria-label',$('directory').title);
  }
  // 草稿只在页面切换或收到新快照时还原，避免输入过程中因重绘丢失光标位置。
  if (idle) {
    if (!catalog && (prev.status!==k || prev.catalog || (s.draft!==undefined && prev!==s))) {
      $('links').value=s.draft || '';
      preview();
    }
    if (s.choosing) note('请在系统窗口中选择保存文件夹。',true);
    else if (s.warning) {
      note(s.warning);
      if (s.warning!==prev.warning) $('note').scrollIntoView({block:'nearest'});
    }
    else if (s.message) note(s.message,true);
    else if (prev.choosing || prev.warning || prev.message) note('');
    return;
  }
  $('links').value='';
  if (settingsOpen) return;
  if (done) {
    if (s.warning) note(s.warning);
    text('total',`已保存 ${s.completed} 项`);
    for(const id of ['videoTitle','index','speed','error','stage','percent']) text(id,'');
    return;
  }
  // 批量任务优先显示逐项进度。暂停中、取消中和等待清理期间改用统一的阶段提示。
  const waiting=k==='paused'||k==='failed', stopping=k==='pausing'||k==='cancelling', clean=k==='cleanup';
  const cards=!!s.items?.length && !stopping && !clean;
  const count=Math.max(0,(s.links || 0)-(s.removed || 0));
  renderItems(cards ? s.items : [],sameBatch);
  for (const id of ['stageRow','videoTitle']) show(id,!cards);
  const active=s.items?.filter(item=>!['paused','queued','pausing','failed'].includes(item.status)).length;
  text('stage',cards && active && count>1 ? `${active} 项进行中` : labels[k]);
  text('index',count>1 ? `共 ${count} 项` : s.attempt>1 ? `第 ${s.attempt} 轮` : '');
  $('percent').parentElement.hidden=cards;
  text('videoTitle',s.title || (waiting ? '继续时会跳过已下载的视频' : '关闭弹窗后可继续下载'));
  const known=s.size>0 && k!=='merging';
  const pct=known ? Math.min(99,Math.floor((s.bytes||0)*100/s.size)) : 0;
  if (known) $('bar').value=pct;else $('bar').removeAttribute('value');
  show('bar',!cards && !clean && (!waiting || known));
  text('percent',known ? `本段 ${pct}%` : k==='merging'?'本段已传输':size(s.bytes));
  const metrics=[];
  if (known && !s.speed) metrics.push(`${size(s.bytes)||'0 B'} / ${size(s.size)}`);
  if (s.speed && !waiting && !stopping) metrics.push(`${size(s.speed)}/s`);
  if (s.eta && !waiting && !stopping) metrics.push(`剩余 ${time(s.eta)}`);
  text('speed',metrics.join(' · '));
  const total=s.total || (count>1 && s.completed<=count ? count : 0);
  const summary=cards && !total && !s.completed ? labels[k] :
    [`已保存 ${s.completed||0}${total?' / '+total:''}`,cards && count>1 && s.speed ? size(s.speed)+'/s' : ''].filter(Boolean).join(' · ');
  const statusCounts=[s.paused>0 && s.paused+' 项已暂停',s.failed>0 && s.failed+' 项失败'].filter(Boolean);
  text('batchSummary',[summary,...statusCounts].join(' · '));
  $('batchSummary').title=[labels[k],$('stage').textContent,summary].filter(Boolean).join(' · ');
  show('error',!!s.message && (waiting||clean) && !s.items?.some(item=>item.message===s.message));text('error',s.message);
  $('cancel').disabled=$('toggle').disabled=stopping;show('cancel',!clean);
  $('cancel').setAttribute('aria-label',count>1?'取消全部下载':'取消下载');
  $('confirm').querySelector('h2').textContent=count>1?'取消整个批次的下载？':'取消本次下载？';
  show('toggle',!recover && (!cards || count>1));
  const toggleText=clean?'重试清理':waiting?k==='failed'?'重试下载':count>1?'全部继续':'继续下载':stopping?labels[k]:count>1?'全部暂停':'暂停下载';
  setTool('toggle',toggleText,clean?'brush':waiting?'play':'pause');
}
// 当前界面渲染了第一帧后才通知后台关闭旧界面，确保弹窗与侧边栏交接时有可用的接收端。
function connect() {
  const client=port=chrome.runtime.connect({name:'popup'});
  let ready=false;
  client.onMessage.addListener(frame=>{
    if (frame.status==='dismissSurface') {dismissSurface(frame.windowId);return;}
    render(frame);
    if (ready) return;
    ready=true;
    nativeSurface.then(native=>{
      if (native && port===client) send('surfaceReady',{windowId:windowID});
    });
  });
  port.onDisconnect.addListener(()=>{void chrome.runtime.lastError;port=null;render({status:'offline'});});
}
// 默认附带当前任务编号。检索相关命令用自身的目录编号覆盖它，便于本地拒绝过期操作。
function send(action, fields={}) {
  if (!port){connect();return;}
  port.postMessage({action,id:state.id,...fields});
}
// 设置页打开时定期刷新共享偏好。非空闲批次始终显示创建时锁定的位置。
function refreshFolder() {
  if (port && state.status==='idle' && state.canRefresh && !state.choosing && !document.hidden) send('refreshFolder');
}
window.addEventListener('focus',refreshFolder);
document.addEventListener('visibilitychange',refreshFolder);
setInterval(()=>{if (settingsOpen) refreshFolder();},4000);
// 输入时更新本地提示并把原文同步到后台，保留用户粘贴的换行和分享文字。
function syncEditor() {
  preview();
  send('editor',{value:$('links').value});
}
$('links').addEventListener('input',syncEditor);
$('links').addEventListener('keydown',e=>{if(e.key==='Enter' && e.ctrlKey) {e.preventDefault();$('start').click();}});
$('clear').onclick=()=>{$('links').value='';syncEditor();$('links').focus();};
// 只在用户点击时读取当前页。推荐流和搜索弹窗的地址不一定包含作品号，
// 用可见播放器补全作品号，并给后台留下短期标签页提示。最终下载仍要重新核对作品。
$('addTab').onclick=async()=>{
  const button=$('addTab');
  button.disabled=true;
  try {
    const [tab]=await chrome.tabs.query({active:true,currentWindow:true});
    if (!/^https?:\/\//i.test(tab?.url)) throw Error();
    let value=tab.url;
    const url=new URL(value);
    const dy=douyinLink(url);
    if (dy) {
      if (!state.canDouyin) return note('请更新配套的 Windows 本地组件，并重新加载 YQ 扩展。');
      let id=dy.id;
      if (url.origin===douyinOrigin) {
        if (!$('douyinAccess').checked && !await setDouyinPermission(true)) return;
        const current=await inspectDouyinTab(tab.id,id);
        if (current.state==='ok' && douyinID(current.id)) id=current.id;
        else if (current.state==='changed') return note('作品已切换，请等画面稳定后再点「使用当前页」。');
        else if (['protected','preview'].includes(current.state)) return note('当前作品受保护或仅提供试看，无法保存。');
        else if (!id) {
          if (current.state==='verify') return note('请在抖音网页完成登录或验证后重试。');
          return note('请在抖音播放一条视频后，再点「使用当前页」。');
        }
        send('douyinTab',{tabId:tab.id,videoId:id});
      }
      value=id ? douyinBase+id : dy.url;
      if (!value) return note(dy.error);
    }
    const old=$('links').value.trim();
    if (parse(old).urls?.includes(value)) {note('当前页已在列表中。',true);return;}
    $('links').value=[old,value].filter(Boolean).join('\n');syncEditor();$('links').focus();
  } catch {note('请切换到视频网页后点扩展图标，或手动粘贴链接。');}
  finally {button.disabled=false;}
};
// 权限申请必须由点击触发。若同时首次检索两站，只显示一次授权对话框。
$('start').onclick=async()=>{
  const result=preview(true);
  if (result.error) return $('links').focus();
  const {bili,dy}=result;
  if (bili && !state.canBili || dy && !state.canDouyin) return note('请更新配套的 Windows 本地组件，并重新加载 YQ 扩展。');
  const askBili=bili && !prefs.biliGuest && !$('biliLogin').checked;
  $('start').disabled=true;
  if (dy && !$('douyinAccess').checked) {
    if (!await setDouyinPermission(true,askBili)) {
      $('start').disabled=false;
      return;
    }
  } else if (askBili) await setBiliPermission(true);
  send('search',{urls:result.urls,concurrency:prefs.concurrency,draft:$('links').value});
};
$('revise').onclick=$('edit').onclick=()=>{
  $('edit').disabled=true;
  send('edit',{id:state.catalog.id});
};
// 用统一的列表事件处理勾选，动态生成的卡片无需逐个绑定监听器。
$('videos').onchange=e=>{
  if (!e.target.matches('.pick')) return;
  const {id,round}=state.catalog;
  send('selection',{id,round,link:Number(e.target.value),checked:e.target.checked});
};
$('all').onchange=e=>{
  const {id,round}=state.catalog;
  send('selection',{id,round,all:true,checked:e.target.checked});
};
// 解析、提交与下载前检查共享 plan.js 内的勾选快照。
$('directory').onclick=$('openFolder').onclick=()=>send('open');
$('choose').onclick=()=>send('choose',{draft:$('links').value,restoreSettings:settingsOpen});
$('defaultFolder').onclick=()=>send('defaultFolder');
$('settings').onclick=()=>setSettings(true);
$('back').onclick=()=>setSettings(false);
document.addEventListener('keydown',e=>{
  if (settingsOpen && !state.choosing && e.key==='Escape') {e.preventDefault(); setSettings(false);}
});
for (const radio of document.querySelectorAll('input[type=radio]')) {
  radio.onchange=()=>saveOption(radio.name,radio.value);
}
$('concurrency').oninput=e=>{
  if (e.target.value && e.target.validity.valid) saveOption('concurrency',e.target.valueAsNumber);
};
$('concurrency').onchange=e=>{
  const n=e.target.valueAsNumber;
  saveOption('concurrency',Number.isFinite(n)?Math.min(8,Math.max(1,Math.round(n))):prefs.concurrency);
};
// 开启完成通知时再向浏览器申请权限，普通下载流程不依赖此项授权。
$('notify').onchange=async e=>{
  let enabled=e.target.checked;
  if (enabled) {
    try {enabled=await chrome.permissions.request({permissions:['notifications']});}
    catch {enabled=false;}
    if (!enabled) note('未获得通知权限，下载完成后仍会显示工具栏标记。');
  }
  saveOption('notify',enabled);
};
$('toggle').onclick=()=>send(state.status==='cleanup'?'clean':['paused','failed'].includes(state.status)?'resume':'pause');
$('retryFailed').onclick=()=>send('retryFailed');
$('resumeAll').onclick=()=>send('resumeAll');
$('queuePage').onchange=e=>{
  const page=Number(e.target.value);
  e.target.value=String(state.page);
  send('page',{page});
};
$('prevPage').onclick=()=>send('page',{page:state.page-1});
$('nextPage').onclick=()=>send('page',{page:state.page+1});
// 记录正在确认的批次，只有用户明确确认且批次未变时才提交取消。
$('cancel').onclick=()=>{confirmation=state.id;render(state);$('keep').focus();};
$('keep').onclick=()=>{confirmation=null;render(state);};
$('discard').onclick=()=>{if(confirmation===state.id && state.id) send('cancel');};
$('again').onclick=()=>send('reset');
$('reconnect').onclick=()=>{$('reconnect').disabled=true;send('reconnect');};
// 在其他扩展界面修改偏好后，同步设置和当前列表的默认画质显示。
window.addEventListener('storage',e=>{
  if (e.key!=='preferences' || !e.newValue) return;
  loadPreferences();
  if (state.catalog && !settingsOpen) renderResults(state.catalog);
});
initControls();initReview();initOptions();connect();
