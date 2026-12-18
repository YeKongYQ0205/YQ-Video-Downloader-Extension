'use strict';

// 侧边栏通过同一页面的查询参数启用窄屏布局。两个界面共用画质菜单、项目操作和完成记录。
const inPanel=location.search==='?panel=1';
document.body.classList.toggle('side',inPanel);
let menuAnchor=null, menuBox=null, deleting=null;
let windowID, switching=false;
// 提前取得所属窗口，确保打开侧边栏的操作直接发生在用户点击时。
// 若页面作为普通标签页打开，就不能用界面切换逻辑关闭它。
const nativeSurface=Promise.all([chrome.windows.getCurrent(),chrome.tabs.getCurrent()])
  .then(([win,tab])=>{
    windowID=win.id;
    return !tab && Number.isInteger(windowID) && windowID>=0;
  }).catch(()=>false);

// 只响应本窗口的交接指令。优先调用浏览器提供的关闭接口，失败时由侧边栏外层页面关闭。
async function dismissSurface(id) {
  if (!(await nativeSurface) || id!==windowID) return;
  if (!inPanel) { window.close();return; }
  if (chrome.sidePanel?.close) {
    try { await chrome.sidePanel.close({windowId:id});return; }
    catch { /* 部分浏览器只允许从侧边栏内部关闭。 */ }
  }
  // 实际界面嵌在 sidepanel.html 中，因此要关闭顶层侧边栏。
  window.top.close();
}

// 估算值带约等号，未知值不显示为零字节，方便区分尚无数据与实际文件大小。
function formatSize(info) {
  return info.size ? (info.estimated?'≈':'')+size(info.size) : '大小未知';
}
// 此处显示媒体码率，按十进制在 kbps 与 Mbps 间切换，区别于以字节计的下载速度。
function formatRate(rate) {
  if (!rate) return '';
  return rate>=1000 ? `${+(rate/1000).toFixed(2)} Mbps` : `${rate} kbps`;
}
// 画质菜单和悬停提示共用同一摘要，缺少的分辨率或码率字段直接省略。
function formatSummary(f,ext=f.ext) {
  return [ext,f.size && formatSize(f),f.width && f.height ? f.width+' × '+f.height : f.height ? f.height+'p' : '',formatRate(f.bitrate)].filter(Boolean).join('  ·  ');
}
// 保留本地组件从 1 开始的选项编号。同容器、同分辨率下，缺失大小的选项可指向
// 信息更完整的一项。即便后者出现在列表末尾，提交的也始终是原始编号。
function qualityNumbers(options) {
  if (!options?.length) return [];
  return options.map((f,i)=>{
    if (f.size || !f.height) return i+1;
    const match=options.findIndex(other=>other.size && other.ext===f.ext &&
      other.height===f.height && (!f.width || !other.width || f.width===other.width));
    return match<0 ? i+1 : match+1;
  });
}
// 优先使用用户逐项指定的画质，其次是与当前偏好一致的解析推荐。偏好改变时再按高度重新挑选。
function choiceIndex({options,link,preferred,probedQuality},c,numbers=qualityNumbers(options)) {
  if (!numbers.length) return 0;
  const custom=c.choices?.[link];
  if (numbers[custom-1]) return numbers[custom-1];
  if ((probedQuality || c.quality)===prefs.quality && numbers[preferred-1]) return numbers[preferred-1];
  const limit=prefs.quality==='best' ? Infinity : Number(prefs.quality);
  const i=options.findIndex(f=>!f.height || (f.edge||f.height)<=limit);
  return numbers[i<0 ? numbers.length-1 : i];
}

// 根据解析状态切换来源、失败原因、试看提示和画质按钮。只有存在其他有效选项时才允许展开。
function displayFormat(row,item,c) {
  const button=row.querySelector('.qualityButton');
  const resolved=item.status==='resolved';
  const info=row.querySelector('.info');
  const status=row.querySelector('.resolution');
  const kind=item.status==='pending' && item.resolving && c.phase==='resolving'?'resolving':item.status;
  status.dataset.state=kind;
  status.textContent=({resolved:'已解析',error:'解析失败',preview:'仅可试看',pending:'待解析',resolving:'解析中'})[kind] || '';
  status.title=item.message || '';
  row.classList.toggle('resolved',resolved);
  button.hidden=!resolved;
  if (!resolved) {
    info.textContent=kind==='preview' ? '无正片权限' : item.message || item.source || '';
    info.title=item.message || info.textContent;
    return;
  }
  const numbers=qualityNumbers(item.options);
  const picked=choiceIndex(item,c,numbers);
  const f=picked ? item.options[picked-1] : item;
  const ext=f.ext || (['M3U8','MPD'].includes(item.format) ? '' : item.format);
  const short=[ext,f.height?(f.edge||f.height)+'p':ext?'':'原画'].filter(Boolean).join(' ');
  button.querySelector('span').textContent=short;
  button.disabled=!numbers.some(n=>n!==picked);
  button.querySelector('svg').toggleAttribute('hidden',button.disabled);
  const description=formatSummary(f,ext);
  button.title=button.disabled ? description : '选择画质 · '+description;
  info.textContent=formatSize(f);
  info.title=description;
  button.setAttribute('aria-label',`视频 ${item.link} 的画质，${short}，${info.textContent}`);
}

// 收起菜单时恢复按钮状态，按需把焦点还给触发按钮，并释放为短弹窗预留的高度。
function closeMenu(focus=false) {
  if (!menuBox) return;
  const anchor=menuAnchor;
  menuBox.hidden=true;
  anchor.setAttribute('aria-expanded','false');
  menuAnchor=menuBox=null;
  document.body.style.removeProperty('--menu-space');
  if (focus && anchor.isConnected) anchor.focus({preventScroll:true});
}
// 根据按钮的实际位置计算菜单边界，限制可见高度和横向位置，让窄侧边栏也能完整操作。
function placeMenu() {
  if (!menuAnchor?.isConnected) {closeMenu();return;}
  const edge=8, gap=6;
  const a=menuAnchor.getBoundingClientRect();
  const box=menuBox;
  const width=document.body.clientWidth;
  const desired=Math.min(280,box.scrollHeight+2);
  let height=document.body.clientHeight;
  // 较矮的弹窗可适当增高，给当前卡片和底部批量按钮留空间。
  // 弹窗达到上限或位于侧边栏时，向剩余空间更宽裕的一侧展开。
  if (!inPanel && box.id==='qualityMenu' && height<600 && a.bottom+desired+gap>height-60) {
    document.body.style.setProperty('--menu-space',Math.min(600,Math.ceil(a.bottom+desired+gap+68))+'px');
    height=document.body.clientHeight;
  }
  const above=a.top-gap-edge, below=height-a.bottom-gap-edge;
  const flip=below<desired && above>below;
  box.style.maxHeight=Math.max(40,Math.min(280,flip?above:below))+'px';
  const left=box.id==='qualityMenu'?a.left:a.right-box.offsetWidth;
  box.style.left=Math.max(edge,Math.min(left,width-edge-box.offsetWidth))+'px';
  box.style.top=(flip ? Math.max(edge,a.top-gap-box.offsetHeight) : a.bottom+gap)+'px';
}
// 重复点击同一按钮会收起菜单，切换到另一行时先解除上个触发按钮的展开状态。
function toggleMenu(anchor,id) {
  if (anchor===menuAnchor) { closeMenu(true);return false; }
  closeMenu();
  menuAnchor=anchor;
  menuBox=$(id);
  menuBox.hidden=false;
  anchor.setAttribute('aria-expanded','true');
  return true;
}
// 本地点击需要转发给后台，其他界面传来的更新只重绘，避免相互回传同一次选择。
function applyChoice(link,option,forward) {
  const c=state.catalog;
  const item=c?.items[link-1];
  if (!item?.options?.[option-1]) return;
  c.choices[link]=option;
  const row=$('videos').children[link-1];
  if (row && !settingsOpen) displayFormat(row,item,c);
  if (forward) send('format',{id:c.id,round:c.round,link,option});
}
// 只创建仍代表独立画质的菜单项，展开后滚动到当前选项并将键盘焦点交给它。
function showQualities(anchor,link) {
  if (!toggleMenu(anchor,'qualityMenu')) return;
  const c=state.catalog;
  const item=c.items[link-1];
  const numbers=qualityNumbers(item.options);
  const selected=choiceIndex(item,c,numbers);
  menuBox.replaceChildren();
  for (const [idx,f] of item.options.entries()) {
    if (numbers[idx]!==idx+1) continue;
    const button=document.createElement('button');
    button.setAttribute('role','option');
    button.setAttribute('aria-selected',String(idx+1===selected));
    button.tabIndex=-1;
    button.textContent=formatSummary(f);
    button.onclick=()=>{
      closeMenu(true);
      // 菜单打开期间另一个窗口可能重新解析，旧菜单的序号不能用在新格式上。
      if (state.catalog?.id!==c.id || state.catalog?.round!==c.round) return;
      applyChoice(link,idx+1,true);
    };
    menuBox.append(button);
  }
  placeMenu();
  const current=menuBox.querySelector('[aria-selected="true"]');
  current.focus({preventScroll:true});
  menuBox.scrollTop=Math.max(0,current.offsetTop-8);
}
// 详情跟随卡片展开。删除前保存批次和下载项编号，等待独立确认框返回。
function showItemActions(row,button) {
  if (!toggleMenu(button,'itemMenu')) return;
  const details=row.querySelector('.itemDetails');
  $('showDetails').querySelector('span').textContent=details.hidden?'下载详情':'收起详情';
  $('showDetails').onclick=()=>{
    closeMenu(true);
    details.hidden=!details.hidden;
    if (!details.hidden) row.scrollIntoView({block:'nearest'});
  };
  $('deleteItem').onclick=()=>{
    closeMenu();
    deleting={id:state.id,link:Number(row.dataset.link)};
    text('removeName',row.querySelector('.itemNo').textContent+' · '+row.querySelector('.title').textContent);
    $('removeDialog').showModal();
  };
  placeMenu();
  $('showDetails').focus({preventScroll:true});
}

// 仅补充或修正有变化的标题，兼顾并发完成时中间插入、同数量替换和重新连接。
let lastFinished=[];
function showCompleted(s) {
  const completed=s.finished || [];
  $('clearDone').setAttribute('aria-disabled',String(s.status!=='done' && !completed.length));
  show('finishedList',completed.length && !settingsOpen && !confirmation);
  const list=$('finishedRows');
  if (completed.length) text('finishedCount',`已完成 ${completed.length} 项`);
  else if (lastFinished.length) {
    list.replaceChildren();
    $('finishedList').open=false;
  }
  for (let i=0;i<completed.length;i++) {
    const item=completed[i], old=lastFinished[i];
    if (old?.link===item.link && old.title===item.title) continue;
    const title=list.children[i] || document.createElement('div');
    title.textContent=title.title=item.title || `视频 ${item.link}`;
    if (!title.parentNode) list.append(title);
  }
  while (list.childElementCount>completed.length) list.lastElementChild.remove();
  lastFinished=completed;
}

// 绑定工具栏、确认框和键盘操作。界面交接进行中忽略重复点击。
function initControls() {
  const panel=$('showPanel');
  if (inPanel) setTool('showPanel','在弹窗中打开','popout');
  panel.onclick=async()=>{
    if (switching) return;
    switching=true;
    try {
      if (inPanel) {
        if (!chrome.action.openPopup || !(await nativeSurface)) throw Error();
        send('openPopup');
      } else {
        if (!chrome.sidePanel?.open || windowID==null) throw Error();
        send('handoff');
        await chrome.sidePanel.open({windowId:windowID});
        // 关闭动画期间再次打开可能复用原面板，此时不会建立新端口或再次发送就绪消息。
        if (await nativeSurface) window.close();
      }
    } catch {
      note(inPanel?'请点浏览器工具栏中的 YQ 图标打开弹窗。':'无法打开侧边栏，请在浏览器的侧边栏菜单中选择 YQ视频下载器。');
      $('note').scrollIntoView({block:'nearest'});
    } finally {
      switching=false;
    }
  };
  $('clearDone').onclick=()=>{
    if ($('clearDone').getAttribute('aria-disabled')!=='true') send('clearDone');
  };
  $('keepItem').onclick=()=>$('removeDialog').close();
  $('removeDialog').onclose=()=>{deleting=null;};
  // 确认时复核批次身份，原任务已结束的对话框不能删除新任务中的同号项目。
  $('confirmRemove').onclick=()=>{
    if (deleting && deleting.id===state.id) send('removeItem',{...deleting,confirmed:true});
    $('removeDialog').close();
  };
  // 点击卡片空白处等同于勾选，点击画质按钮只切换菜单，不改变勾选。
  $('videos').onclick=e=>{
    const row=e.target.closest('.choice');
    if (!row || e.target.closest('input')) return;
    const button=e.target.closest('.qualityButton');
    if (button) {showQualities(button,Number(row.querySelector('input').value));return;}
    row.querySelector('input').click();
  };
  document.addEventListener('pointerdown',e=>{
    if (menuBox && !menuBox.contains(e.target) && !menuAnchor.contains(e.target)) closeMenu();
  });
  // 上下方向键循环切换焦点，Home、End 定位首尾。键盘退出菜单时把焦点还给原按钮。
  document.addEventListener('keydown',e=>{
    if (!menuBox) return;
    if (e.key==='Escape') e.preventDefault();
    if (e.key==='Escape' || e.key==='Tab') return closeMenu(true);
    const buttons=[...menuBox.querySelectorAll('button')];
    const i=buttons.indexOf(document.activeElement);
    const next={ArrowUp:i-1,ArrowDown:i+1,Home:0,End:buttons.length-1}[e.key];
    if (next!=null) {
      e.preventDefault();
      buttons[(next+buttons.length)%buttons.length].focus();
    }
  });
  // 列表滚动时关闭悬浮菜单，窗口改变大小时则根据新边界重新定位。
  document.querySelector('main').addEventListener('scroll',()=>closeMenu(),{passive:true});
  window.addEventListener('resize',()=>{if(menuBox) placeMenu();});
  const tip=$('toolTip');
  let timer;
  function hideTip() {clearTimeout(timer);tip.hidden=true;}
  for (const b of $('toolbar').querySelectorAll('button')) {
    b.removeAttribute('title');
    const showTip=()=>{
      hideTip();
      timer=setTimeout(()=>{
        if (!b.offsetWidth || menuBox) return;
        const r=b.getBoundingClientRect();
        tip.textContent=b.getAttribute('aria-label');
        tip.hidden=false;
        tip.style.top=r.bottom+8+'px';
        tip.style.left=Math.max(8,Math.min(r.left+(r.width-tip.offsetWidth)/2,document.body.clientWidth-tip.offsetWidth-8))+'px';
      },220);
    };
    b.addEventListener('mouseenter',showTip);
    b.addEventListener('focus',()=>{if(b.matches(':focus-visible')) showTip();});
    for (const event of ['mouseleave','blur','click']) b.addEventListener(event,hideTip);
  }
}
