"""离线测量弹窗对相同一组消息的处理耗时。只计同步脚本，排除页面启动、网络和浏览器绘制。"""
import argparse
import json
import os
from pathlib import Path
from statistics import median

from playwright.sync_api import sync_playwright
from popup import init_js, root


scenarios = r"""() => {
    const elapsed = {};
    const measure = (name, action) => {
        const start=performance.now();
        action();
        elapsed[name]=performance.now()-start;
    };
    recv(idle);
    const links=Array.from({length:50},(_,i)=>'https://example.test/视频'+i+'.mp4').join('\n');
    document.querySelector('#links').value=links;
    measure('preview_100',()=>{ for(let i=0;i<100;i++) preview(); });
    const longPath='https://example.test/'+'.'.repeat(8000)+'end';
    measure('punctuation_5',()=>{
        for(let i=0;i<5;i++) if (parse(longPath).urls?.[0]!==longPath) throw Error('路径被截断');
    });

    const catalog=makeCatalog(1000,'many',1000);
    const results=catalog.catalog.items;
    catalog.catalog.items=results.map(({link,title})=>({link,title,status:'pending',resolving:true}));
    catalog.catalog.phase='resolving';
    recv(catalog);
    const updates=results.map((item,i)=>({status:'catalog',phase:i===999?'resolved':'resolving',
        id:'many',round:2,revision:6,completed:i+1,items:[item]}));
    measure('resolve_1000',()=>updates.forEach(recv));
    if (document.querySelectorAll('.choice.resolved').length!==1000) throw Error('目录没有解析完成');
    measure('selection_200',()=>{
        for(let i=0;i<200;i++) recv({status:'selection',id:'many',round:2,revision:7+i,link:500,checked:i%2===1});
    });
    if (document.querySelectorAll('.pick:checked').length!==1000) throw Error('勾选不同步');

    const frames=Array.from({length:100},(_,i)=>{
        const frame=makeBatch();
        frame.items[0].bytes=3000*(i+1);
        return frame;
    });
    recv(makeBatch());
    measure('progress_100',()=>frames.forEach(recv));
    if (document.querySelector('#items .track').getAttribute('aria-valuenow')!=='99') throw Error('进度不同步');
    const finished=Array.from({length:250},(_,i)=>({link:i+1,title:'已完成 '+(i+1)}));
    const saves=finished.map((_,i)=>({...makeBatch('downloading',0),finished:finished.slice(0,i+1),completed:i+1}));
    measure('finish_250',()=>saves.forEach(recv));
    if (document.querySelector('#finishedRows').childElementCount!==250) throw Error('已完成项缺失');
    return elapsed;
}"""


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--extension', type=Path, default=root / 'extension')
    parser.add_argument('--chrome', default=os.getenv('YQ_REVIEW_CHROME'))
    parser.add_argument('--runs', type=int, default=7)
    args = parser.parse_args()
    if args.runs < 1:
        parser.error('--runs 至少为 1')
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=args.chrome, headless=True)
        try:
            page = browser.new_page(offline=True, viewport={'width': 480, 'height': 600})
            page.add_init_script(init_js)
            page.goto((args.extension / 'popup.html').resolve().as_uri())
            page.evaluate(scenarios)  # 预热，不计入中位数。
            samples = [page.evaluate(scenarios) for _ in range(args.runs)]
            print(json.dumps({'chromium': browser.version, 'samples_ms': samples,
                              'median_ms': {key: median(x[key] for x in samples) for key in samples[0]}}))
        finally:
            browser.close()


if __name__ == '__main__':
    main()
