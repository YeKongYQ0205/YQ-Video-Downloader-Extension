// 模板只保存通过校验的文本。最终文件名与磁盘预算均由本机组件独立生成和校验。
const namingExamples={剧名:'星河',集号:'12',标题:'夏日',画质:'1080P',编码:'H.264',序号:'01'};
const nameField=/\{(剧名|集号|标题|画质|编码|序号)\}/g;

function validNaming(value) {
  if (!value) return true;
  const rest=value.replace(nameField,'');
  return value.length<=80 && rest!==value && !/[{}\\/:*?"<>|%\p{Cc}\p{Cf}]/u.test(rest);
}
function displayNaming() {
  const input=$('naming'), value=input.value.trim();
  const valid=validNaming(value);
  input.setAttribute('aria-invalid',String(!valid));
  text('namePreview',!valid ? '尚未保存。请插入有效字段，勿使用路径或特殊符号。' :
    value ? '示例  '+value.replace(nameField,(_,key)=>namingExamples[key])+'.mp4' : '默认按视频标题命名，批量下载时自动编号。');
  return valid;
}
function initNaming() {
  const input=$('naming');
  // 窄窗口把字段按钮和预览一起移入视野，编辑过程中不再改变滚动位置。
  input.onfocus=()=>$('namingOptions').scrollIntoView({block:'nearest'});
  const update=()=>{
    if (displayNaming() && prefs.naming!==input.value.trim()) saveOption('naming',input.value.trim());
  };
  input.oninput=update;
  input.onchange=update;
  $('nameTokens').onclick=e=>{
    if (!e.target.matches('button')) return;
    const field='{'+e.target.textContent+'}';
    if (input.value.length+field.length-(input.selectionEnd-input.selectionStart)>80) return note('模板最多 80 字。');
    input.setRangeText(field,input.selectionStart,input.selectionEnd,'end');
    input.focus();
    update();
  };
  $('nameDefault').onclick=()=>{ input.value='';update();input.focus(); };
}

// 标题、大小和格式选择来自同一份目录。预检与提交共用构造逻辑，防止界面切换画质后沿用旧估算。
let planTimer,planTicket=0,review=null,repeatRequest=null;
function selectionFields(c) {
  const {id,selected,round,revision}=c;
  const {quality,concurrency,notify,naming}=prefs;
  const formats={};
  for (const link of selected) {
    const idx=choiceIndex(c.items[link-1],c);
    if (idx) formats[link]=idx;
  }
  return {id,selected,quality,concurrency,notify,formats,round,revision,folder:state.folder,...(naming ? {naming} : {})};
}

function clearReview() {
  clearTimeout(planTimer);
  ++planTicket;
  repeatRequest=review=null;
  show('reviewLine',false);
  for (const id of ['spaceDialog','repeatDialog']) if ($(id).open) $(id).close();
}

function schedulePlan(c,immediate=false) {
  clearTimeout(planTimer);
  const available=state.canPlan && !settingsOpen && !state.choosing && !!c?.selected.length &&
    !['searching','resolving'].includes(c.phase);
  if (!available) {clearReview();return;}
  const ticket=++planTicket;
  if ($('repeatDialog').open) $('repeatDialog').close();
  repeatRequest=null;
  review=null;
  show('reviewLine',true);
  $('planSummary').disabled=true;
  $('planSummary').classList.remove('warning');
  text('planText','正在检查保存空间…');
  $('refreshPlan').disabled=true;
  const check=()=>{
    if (ticket===planTicket && state.catalog===c) send('plan',{...selectionFields(c),ticket});
  };
  if (immediate) check();
  else planTimer=setTimeout(check,180);
}

function updateActions(c) {
  const busy=c.phase==='resolving', n=c.selected.length;
  const partial=!!state.canPlan && !!n && n<c.items.length;
  $('resolve').querySelector('span').textContent=busy?'停止解析':partial?'解析选中':'解析全部';
  $('resolve').querySelector('use').setAttribute('href',busy?'#stop':'#scan');
  $('resolve').title=busy?'停止解析并保留已解析的信息':partial?'只解析勾选的 '+n+' 项':'解析所有视频的画质、时长和大小';
  $('resolve').disabled=$('resolveAll').disabled=!!state.choosing || !c.items.length;
  show('resolveAll',partial && !busy);
  schedulePlan(c);
}

function resolveSelection(all) {
  const c=state.catalog;
  const {id,phase,selected,revision,round}=c;
  const subset=!all && state.canPlan && selected.length && selected.length<c.items.length && phase!=='resolving';
  $('resolve').disabled=$('resolveAll').disabled=$('download').disabled=true;
  clearTimeout(planTimer);
  send(phase==='resolving'?'stopResolve':'resolve',{id,quality:prefs.quality,concurrency:prefs.concurrency,
    ...(subset ? {selected,revision,round} : {})});
}

function submitSelection(repeat='') {
  const c=state.catalog;
  if (!c?.selected.length || c.phase==='resolving' || state.choosing) return;
  if (!state.canPlan && prefs.naming) return note('请先更新配套 Windows 本地组件，再使用自定义命名。');
  const fields=selectionFields(c);
  if (repeat) {
    if (!repeatRequest || repeatRequest.ticket!==planTicket) return;
    Object.assign(fields,{repeat,duplicates:repeatRequest.plan.duplicates});
    $('repeatDialog').close();
    repeatRequest=null;
  }
  clearTimeout(planTimer);
  if (state.canPlan) fields.ticket=++planTicket;
  for (const id of ['download','resolve','resolveAll','edit','planSummary']) $(id).disabled=true;
  send('startSelected',fields);
}

function receivePlan(s) {
  const c=state.catalog, p=s.plan;
  if (!c || !p || s.id!==c.id || s.ticket!==planTicket || s.round!==c.round || s.revision!==c.revision) return;
  review=p;
  const bytes=n=>size(n)||'0 B';
  // 零剩余空间确实是 0 B，尚未取得任何大小时则没有可展示的用量估算。
  const estimate=(n,label)=>p.unknown && !n ? '占用未知' : (p.unknown?'已知项':'')+label+bytes(n);
  const saved=p.duplicates?.length||0;
  const need=p.same?p.sharedNeed:p.outputNeed;
  const free=p.same?Math.min(p.outputFree,p.tempFree):p.outputFree;
  const warning=[p.block,p.warning].filter(Boolean).join(' ');
  const labels=[saved?'已保存 '+saved+' 项':'',p.block?'请检查空间':p.warning?'记录异常':
    p.unknown?p.unknown+' 项大小未知':'预计 '+bytes(need),
    p.same?'同盘余 '+bytes(free):'成品余 '+bytes(free)+' · 临时余 '+bytes(p.tempFree)];
  text('planText',labels.filter(Boolean).join(' · '));
  $('planSummary').classList.toggle('warning',!!warning);
  $('planSummary').title=warning||$('planText').textContent+'，点击查看详情';
  $('planSummary').disabled=$('refreshPlan').disabled=false;
  text('spaceTotal',p.same?'共用磁盘 · '+estimate(need,'预计占用 ')+' · 可用 '+bytes(free):'成品和临时文件分盘保存');
  text('outputSpace',estimate(p.outputNeed,'成品约 ')+' · 可用 '+bytes(p.outputFree));
  text('outputLocation',state.folder);
  text('tempSpace',estimate(p.tempNeed,'临时峰值约 ')+' · 可用 '+bytes(p.tempFree));
  text('tempLocation',p.tempFolder);
  for (const id of ['exampleLabel','planExample']) show(id,!!p.example);
  text('planExample',p.example);
  text('spaceHelp',[p.unknown?'有 '+p.unknown+' 项大小未知，未计入预算。可先解析再检查。':'',
    p.same?'共用磁盘时，已扣除移动文件时的重复占用。':'',
    '估算考虑并发和合并，下载时实际占用可能变化。'].filter(Boolean).join(' '));
  text('spaceWarning',warning);show('spaceWarning',!!warning);
  if (!p.confirm || !saved) return;
  repeatRequest=s;
  for (const id of ['download','resolve','resolveAll','edit']) $(id).disabled=false;
  text('repeatTitle',saved+' 项已保存');
  $('repeatList').replaceChildren(...p.duplicates.map(n=>{
    const li=document.createElement('li');
    li.textContent=c.items[n-1]?.title || '视频 '+n;
    li.title=li.textContent;
    return li;
  }));
  text('repeatHelp',saved===c.selected.length?'全部跳过将保留当前列表。重新下载会保留原文件。':
    '跳过后将下载其余 '+(c.selected.length-saved)+' 项。重新下载会保留原文件。');
  $('repeatDialog').showModal();
}

function initReview() {
  initNaming();
  $('resolve').onclick=()=>resolveSelection(false);
  $('resolveAll').onclick=()=>resolveSelection(true);
  $('download').onclick=()=>submitSelection();
  $('planSummary').onclick=()=>{ if (review) $('spaceDialog').showModal(); };
  $('refreshPlan').onclick=()=>schedulePlan(state.catalog,true);
  $('closePlan').onclick=()=>$('spaceDialog').close();
  $('returnToList').onclick=()=>$('repeatDialog').close();
  $('skipSaved').onclick=()=>submitSelection('skip');
  $('downloadAgain').onclick=()=>submitSelection('again');
}
