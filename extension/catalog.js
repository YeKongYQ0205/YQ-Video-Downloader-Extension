'use strict';

// 后台与各界面共用勾选规则。首次预选、全选和旧版整表消息都按目录顺序生成编号。
// 单项回执只插入或移除一个编号，重复回执不产生重复项。
function selectCatalog(c,{all,link,checked}) {
  if (all===true) {
    c.selected=checked ? c.items.filter(row=>row.status!=='preview').map(row=>row.link) : [];
    return;
  }
  const selected=c.selected;
  const i=selected.findIndex(n=>n>=link);
  if (i<0) {
    if (checked) selected.push(link);
  } else if (selected[i]===link) {
    if (!checked) selected.splice(i,1);
  } else if (checked) selected.splice(i,0,link);
}

// 仅可试看时一起清除原勾选和画质。返回值告知后台是否需要更新选择版本。
function putCatalogRow(c,row) {
  const link=row.link;
  c.items[link-1]=row;
  if (row.status!=='preview') return false;
  const index=c.selected.indexOf(link);
  const changed=index>=0 || !!c.choices[link];
  if (index>=0) c.selected.splice(index,1);
  delete c.choices[link];
  return changed;
}
