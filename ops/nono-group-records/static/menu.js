'use strict';
// Independent entry; no edits to the original bundles, router, login, or logging.
(() => {
  if (window.__nonoGroupRecordsMenu) return;
  window.__nonoGroupRecordsMenu = true;
  function attach() {
    for (const logs of document.querySelectorAll('a[href="/logs"]')) {
      const parent=logs.parentElement;
      if(!parent||parent.querySelector('[data-nono-group-records]'))continue;
      const link=logs.cloneNode(true);link.href='/group-records';link.dataset.nonoGroupRecords='true';
      link.removeAttribute('aria-current');link.removeAttribute('data-active');link.title='群数据：入退群、撤回原文与永久禁言';
      const walker=document.createTreeWalker(link,NodeFilter.SHOW_TEXT);let node;
      while((node=walker.nextNode())){
        if(node.textContent.trim()==='日志')node.textContent=node.textContent.replace('日志','群数据');
        else if(node.textContent.includes('实时事件流'))node.textContent='入退群与撤回原文';
      }
      link.addEventListener('click',event=>{event.preventDefault();event.stopPropagation();window.location.assign('/group-records');});
      logs.after(link);
    }
  }
  let scheduled=false;
  new MutationObserver(()=>{if(scheduled)return;scheduled=true;queueMicrotask(()=>{scheduled=false;attach();});}).observe(document.documentElement,{childList:true,subtree:true});
  attach();
})();
