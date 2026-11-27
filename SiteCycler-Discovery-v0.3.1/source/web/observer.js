// Site Cycler 0.2 — injected, read-only evidence collector.
// This script never clicks, submits, intercepts requests or reads browser
// storage. It only runs on a Go-generated hostname allowlist.
(()=>{
 'use strict';
 const DOMAIN_ALLOWLIST = __SITE_CYCLER_ALLOWED_HOSTS__;
 const allowed=()=>DOMAIN_ALLOWLIST.includes(location.hostname.toLowerCase()) && (location.hostname!=='127.0.0.1'||(location.port==='__SITE_CYCLER_LOCAL_PORT__'&&location.pathname.startsWith('/demo/')));
 if(!allowed()) return {allowed:false,url:location.href};
 const SESSION_ID=__SITE_CYCLER_SESSION__;
 const RULES=__SITE_CYCLER_RULES__.filter(x=>x.domain===location.hostname.toLowerCase() || (location.hostname.toLowerCase().startsWith('www.')&&x.domain===location.hostname.toLowerCase().slice(4)));
 const S=window.__SiteCyclerProbe;
 if(S){if(S.session!==SESSION_ID)S.resetSession(SESSION_ID);S.setRules(RULES);return S.flush();}
 const queue=[];let lost=0,suppressed=0;let seq=0;let lastCapture=0;
 let rules=RULES||[];
 const CLIP=(s,n=3000)=>String(s??'').slice(0,n);
 const safeURL=s=>CLIP(s,2500).replace(/([?&](?:token|access_token|refresh_token|auth|secret|signature|session|code|key)=)[^&#]+/gi,'$1[WITHHELD]');
 const selector=el=>{
  if(!el||el.nodeType!==1) return '(text)';
  let parts=[],i=0;
  for(let e=el;e&&e.nodeType===1&&i<12;e=e.parentElement,i++){
    let p=e.localName||'unknown';
    // IDs are most useful for reproducible observer annotations.
    if(e.id&&!/\s/.test(e.id)&&e.id.length<75){p+='#'+CSS.escape(e.id);parts.unshift(p);break;}
    let n=1;for(let a=e.previousElementSibling;a;a=a.previousElementSibling)if(a.localName===e.localName)n++;
    p+=':nth-of-type('+n+')';parts.unshift(p);
  }
  return parts.join(' > ');
 };
 const redactMatch=(el)=>{
  if(!el||el.nodeType!==1)return false;
  if(el.matches?.('input[type="password"],input[autocomplete="current-password"],input[autocomplete="new-password"]'))return true;
  for(const r of rules){if(r.mode!=='redact')continue;try{if(el.matches(r.selector)||el.closest(r.selector))return true;}catch{}}
  return false;
 };
 const ruleMode=el=>{
  if(!el||el.nodeType!==1)return '';
  for(const r of rules){try{if(el.matches(r.selector)||el.closest(r.selector))return r.mode;}catch{}}
  return '';
 };
 const describe=el=>{
  if(!el||el.nodeType!==1)el=el?.parentElement||document.body;
  if(!el)return {};
  const redacted=redactMatch(el), mode=ruleMode(el);
  const kind=el.getAttribute?.('type')||'';
  let value='';
  if(!redacted&&el.matches?.('input:not([type="password"]),select,textarea'))value=CLIP(el.value,250);
  // On a massive container (e.g. <body>), serializing outerHTML for every
  // tiny mutation is expensive. Capture the shallow element context here;
  // detailed full HTML remains available in the periodic snapshots.
  const container=(el===document.body || el===document.documentElement || el.childElementCount>150);
  const text=redacted?'[WITHHELD]':container?CLIP(el.firstElementChild?.textContent,500):CLIP(el.innerText||el.textContent,500);
  const html=redacted?'[WITHHELD]':container?CLIP(el.cloneNode(false).outerHTML,600)+' [container; children in snapshots]':CLIP(el.outerHTML,2800);
  return {path:selector(el),tag:el.localName||'',mode:mode||undefined,redacted,
    text,html,value:redacted?'[WITHHELD]':value,disabled:!!el.disabled,elementType:kind||undefined};
 };
 const enqueue=(type,el,extra={})=>{
  if(!allowed())return;
  if(type==='mutation'&&ruleMode(el)==='noise'){suppressed++;return;}
  if(queue.length>=6000){lost++;return;}
  const item={seq:++seq,at:new Date().toISOString(),type,url:safeURL(location.href),...describe(el),...extra};
  // User interactions are streamed immediately through the CDP binding. This
  // preserves clicks that navigate away before the next periodic poll.
  if(type==='interaction' && typeof window.__SiteCyclerEvent==='function'){
    try{window.__SiteCyclerEvent(JSON.stringify(item))}catch{}
  }
  queue.push(item);
 };
 const trackEvent=e=>{
  if(!allowed())return;
  const target=e.target?.nodeType===1?e.target:e.target?.parentElement;
  if(e.type==='input')return; // No raw keystroke capture. Change/submit remain recorded.
  enqueue('interaction',target,{event:e.type,isTrusted:e.isTrusted});
 };
 for(const event of ['click','change','submit'])document.addEventListener(event,trackEvent,true);
 const observeRoot=root=>{
  try{new MutationObserver(ms=>{
    for(const m of ms){
      const el=m.target.nodeType===1?m.target:m.target.parentElement;
      const extra={mutation:m.type};
      if(m.type==='attributes'){
       extra.attribute=m.attributeName;
       extra.before=CLIP(m.oldValue,250);
       extra.after=CLIP(el?.getAttribute?.(m.attributeName),250);
      }
      if(m.type==='characterData')extra.before=CLIP(m.oldValue,400);
      if(m.type==='childList'){
        const brief=n=>({tag:n.nodeName,path:selector(n.nodeType===1?n:n.parentElement),html:CLIP(n.outerHTML||n.textContent,1300)});
        extra.children={added:m.addedNodes.length,removed:m.removedNodes.length,
          addedPreview:[...m.addedNodes].slice(0,8).map(brief),removedPreview:[...m.removedNodes].slice(0,8).map(brief)};
      }
      enqueue('mutation',el,extra);
    }
  }).observe(root,{childList:true,subtree:true,attributes:true,attributeOldValue:true,characterData:true,characterDataOldValue:true})}
  catch{}
 };
 observeRoot(document);
 document.addEventListener('DOMContentLoaded',()=>enqueue('document',document.documentElement,{phase:'domcontentloaded'}),{once:true});
 window.addEventListener('load',()=>enqueue('document',document.documentElement,{phase:'load'}),{once:true});
 window.addEventListener('pagehide',()=>{try{window.__SiteCyclerEvent?.(JSON.stringify({seq:++seq,at:new Date().toISOString(),type:'navigation',phase:'pagehide',url:safeURL(location.href)}))}catch{}});
 window.addEventListener('hashchange',()=>enqueue('navigation',document.documentElement,{phase:'hashchange'}));
 window.addEventListener('popstate',()=>enqueue('navigation',document.documentElement,{phase:'popstate'}));
 try{
   const po=new PerformanceObserver(list=>{
     for(const e of list.getEntries()){
       if(queue.length>=6000){lost++;continue;}
       queue.push({seq:++seq,at:new Date().toISOString(),type:'resource',url:safeURL(location.href),resourceURL:safeURL(e.name),initiatorType:e.initiatorType||'',durationMs:Math.round(e.duration),transferSize:e.transferSize||0});
     }
   });po.observe({type:'resource',buffered:true});
 }catch{}
 const snapshot=()=>{
  const cloned=document.documentElement?.cloneNode(true);
  if(cloned){
    // Mask conventional password fields before serializing. No script or
    // form submission happens on this detached clone.
    for(const el of cloned.querySelectorAll('input[type="password"],input[autocomplete="current-password"],input[autocomplete="new-password"]')){
      for(const attr of [...el.attributes])if(attr.name!=='type'&&attr.name!=='autocomplete')el.removeAttribute(attr.name);
      el.setAttribute('data-sitecycler-masked','password');
    }
    for(const r of rules.filter(x=>x.mode==='redact')){
      let matches=[];try{matches=[...cloned.querySelectorAll(r.selector)]}catch{}
      for(const el of matches){for(const a of [...el.attributes])el.removeAttribute(a.name);el.textContent='[WITHHELD BY OBSERVER RULE]';el.setAttribute('data-sitecycler-masked',r.selector)}
    }
  }
  const html=cloned?.outerHTML||'';
  const safeText=cloned?.textContent||'';
  const controls=[...document.querySelectorAll('input,select,textarea,button,a,[role="button"]')].slice(0,450).map(el=>{
    const info=describe(el);return {path:info.path,tag:info.tag,elementType:info.elementType,text:CLIP(info.text,220),html:CLIP(info.html,800),disabled:info.disabled,redacted:info.redacted,mode:info.mode};
  });
  const maskRects=[];
  const maskElement=(el,reason)=>{
    const r=el.getBoundingClientRect();
    if(r.width>1&&r.height>1&&maskRects.length<200)maskRects.push({x:r.left,y:r.top,w:r.width,h:r.height,reason});
  };
  for(const el of document.querySelectorAll('input[type="password"],input[autocomplete="current-password"],input[autocomplete="new-password"],input[autocomplete="one-time-code"]'))maskElement(el,'credential-field');
  for(const rule of rules.filter(r=>r.mode==='redact')){
    try{for(const el of document.querySelectorAll(rule.selector))maskElement(el,'redaction-rule')}catch{}
  }
  const frames=[...document.querySelectorAll('iframe')].slice(0,80).map(el=>{
    const src=el.getAttribute('src')||'';
    if(src){try{const u=new URL(src,location.href);
      if(!DOMAIN_ALLOWLIST.includes(u.hostname.toLowerCase()) || (u.hostname==='127.0.0.1'&&!u.pathname.startsWith('/demo/')))maskElement(el,'off-allowlist-frame');
    }catch{maskElement(el,'unknown-frame')}}
    return {path:selector(el),src:safeURL(src),title:el.title||''};
  });
  const canvas=[...document.querySelectorAll('canvas')].slice(0,100).map(el=>({path:selector(el),width:el.width,height:el.height}));
  const shadow=[];
  for(const el of [...document.querySelectorAll('*')].slice(0,5000)){
    if(el.shadowRoot)shadow.push({host:selector(el),html:CLIP(el.shadowRoot.innerHTML,24000)});
    if(shadow.length>=100)break;
  }
  return {at:new Date().toISOString(),url:safeURL(location.href),title:document.title,readyState:document.readyState,
    html:CLIP(html,1800000),htmlTruncated:html.length>1800000,
    text:CLIP(safeText,110000),textTruncated:safeText.length>110000,
    controls,frames,canvas,openShadowRoots:shadow,
    visibleTextApproximation:'detached DOM textContent (includes hidden text; excludes password values on masked nodes)',
    counters:{elements:document.querySelectorAll('*').length,forms:document.forms.length,links:document.links.length,images:document.images.length},
    hasPasswordField:!!document.querySelector('input[type="password"]'),hasRedactionRules:rules.some(x=>x.mode==='redact'),maskRects,
    viewport:{width:window.innerWidth,height:window.innerHeight,devicePixelRatio:window.devicePixelRatio}};
 };
 const probe={
  session:SESSION_ID,
  resetSession(id){queue.length=0;lost=0;suppressed=0;lastCapture=0;this.session=id},
  setRules(newRules){rules=newRules||[]},
  flush(){
    const events=queue.splice(0,queue.length);
    const overflow=lost;lost=0;const ignored=suppressed;suppressed=0;
    const now=Date.now();let full=null;
    if(now-lastCapture>=12000||events.some(e=>e.type==='interaction')){full=snapshot();lastCapture=now;}
    return {allowed:true,url:safeURL(location.href),title:document.title,at:new Date().toISOString(),events,overflow,suppressed:ignored,snapshot:full};
  }
 };
 Object.defineProperty(window,'__SiteCyclerProbe',{value:probe,configurable:false,enumerable:false});
 enqueue('document',document.documentElement,{phase:'observer-attached'});
 return probe.flush();
})()
