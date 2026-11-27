'use strict';
const el=id=>document.getElementById(id), token=el('app').dataset.token, instance=el('app').dataset.instance;
let currentState=null, busyAction=false, showAll=false;
const esc=s=>String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const shorten=(s,n=110)=>s&&String(s).length>n?String(s).slice(0,n)+'…':String(s||'');
const timeStamp=s=>s?new Date(s).toLocaleTimeString([], {hour:'2-digit',minute:'2-digit'}):'';
async function action(type,params={}){
 if(busyAction)return;
 if(type==='new_sweep'&&!confirm('Start a new sweep? Export your current recording first. Past archives remain on disk; the next Start begins a fresh session. Checked dates are kept.'))return;
 busyAction=true;
 try{
  const resp=await fetch('/api/action',{method:'POST',headers:{'Content-Type':'application/json','X-Site-Cycler-Token':token},body:JSON.stringify({type,params})});
  const data=await resp.json();if(!resp.ok)throw Error(data.error||'Action failed');
  el('notice').hidden=true;
  if(type==='quit'){
   document.body.innerHTML='<div style="font:18px system-ui;color:#fff;padding:40px"><h2>Site Cycler is closing.</h2><p>Your progress and observations are kept.</p><p>If this dashboard window stays open, you can close it normally.</p><button onclick="window.close()" style="padding:12px">Close dashboard</button></div>';
   setTimeout(()=>window.close(),350);
   return;
  }
  await refresh();
 }catch(e){el('notice').textContent=String(e.message||e);el('notice').hidden=false}
 finally{busyAction=false}
}
document.addEventListener('click',e=>{const b=e.target.closest('button');if(b?.dataset.action)action(b.dataset.action)});
el('showQueue').addEventListener('click',()=>{showAll=!showAll;if(currentState)render(currentState)});
function render(s){
 currentState=s;
 const current=s.current;
 const total=s.totalSites||0, count=s.sweepCount||0;
 el('progress').textContent=`${count} of ${total}`;
 el('remaining').textContent=s.sweepComplete?'Sweep complete':`${s.remaining} left this sweep`;
 el('progressBar').style.width=(total?Math.round(100*count/total):0)+'%';
 el('visit').textContent=s.busy?'Opening website…':s.sweepComplete?'All visited once':s.started?'Exploring':'Paused / ready';
 el('siteName').textContent=current?current.name:s.sweepComplete?'Sweep complete!':'Choose Start to begin.';
 el('siteURL').textContent=current?current.url:'Uses its own Chrome profile; browser passwords may differ from regular Chrome.';
 el('checkNote').textContent=s.sweepComplete?'All entries were opened once. Export your observations or begin a new sweep.':(current&&current.lastChecked&&new Date(current.lastChecked).getFullYear()>1900?'Last checked: '+new Date(current.lastChecked).toLocaleString()+' · Checking is not a claim confirmation.':'“Checked” means you reviewed this website, not that any gameplay task succeeded.');
 const buttons=[];
 if(!s.started&&!s.sweepComplete)buttons.push(`<button class="primary" data-action="start" ${s.busy?'disabled':''}>${current?'▶ Resume current website':'▶ Start oldest website'}</button>`);
 if(s.started){
  buttons.push(`<button class="primary" data-action="checked" ${s.busy?'disabled':''}>✓ Checked → Next</button>`);
  buttons.push(`<button class="secondary" data-action="next" ${s.busy?'disabled':''}>Next without checking</button>`);
  buttons.push(`<button data-action="capture" ${s.busy?'disabled':''}>◉ Observe now</button>`);
  buttons.push('<button data-action="stop">Pause</button>');
 }
 if(s.sweepComplete)buttons.push('<button class="primary" data-action="new_sweep">↻ Start a new sweep</button>');
 el('actions').innerHTML=buttons.join('');
 const pending=s.candidates.filter(x=>!x.seen);
 const visited=s.candidates.filter(x=>x.seen);
 el('queueCount').textContent=`${pending.length} upcoming · ${visited.length} visited`;
 const list=showAll?s.candidates:[...pending.slice(0,14), ...visited.slice(0,2)];
 el('queueItems').innerHTML=list.map((x,i)=>`<div class="qitem ${x.seen?'already':''}"><span class="rank">${x.seen?'✓':pending.indexOf(x)+1}</span><div class="qbody"><div class="qname">${esc(x.name)}${current?.id===x.id?' <span class="current">(current)</span>':''}</div><div class="qreason">${esc(x.orderReason||'')} · ${esc(shorten(x.url,78))}</div></div><span class="qstatus">${x.seen?'visited':'upcoming'}</span></div>`).join('')||'<p class="smallgray">All websites visited in this sweep.</p>';
 el('showQueue').textContent=showAll?'Show fewer':`Show entire list (${s.candidates.length})`;
 el('showQueue').hidden=s.candidates.length<=16;
 el('eventItems').innerHTML=[...s.events].reverse().slice(0,7).map(x=>`<div class="event"><span class="eventtime">${timeStamp(x.at)}</span><b>${esc(x.type)}</b> · ${esc(shorten(x.message,220))}</div>`).join('')||'<p class="smallgray">No observations yet.</p>';
 el('stateLocation').textContent='Stored locally · '+shorten(s.dataLocation,65);
 el('export').href='/api/export?token='+encodeURIComponent(token);
 const rec=s.recorder||{};
 el('recStatus').textContent=rec.limitHit?'RECORDING LIMIT':rec.active?'RECORDING':'NOT RECORDING';
 el('recStatus').className='record-label'+(rec.active?' live':'');
 el('rEvents').textContent=(rec.events||0).toLocaleString();
 el('rSnapshots').textContent=(rec.snapshots||0).toLocaleString();
 el('rScreens').textContent=(rec.screenshots||0).toLocaleString();
 el('recDetails').textContent=(rec.latest?`Session ${rec.latest} · ${Math.round((rec.bytes||0)/1048576*10)/10} MB retained locally. `:'No session recorded yet. ')+(rec.limitHit?'Recording size cap reached: export now.':rec.active?'Recording allowed sites while you browse.':'Latest session remains available for export.');
 el('rulesCount').textContent=`Observer annotations: ${s.ruleCount||0} rules · stored locally`;
 el('sessionExport').href=rec.latest?'/api/export-session?token='+encodeURIComponent(token):'#';
 el('sessionExport').classList.toggle('disabled',!rec.latest);
 if(s.error){el('notice').textContent=s.error;el('notice').hidden=false}
}
async function refresh(){try{const r=await fetch('/api/state',{cache:'no-store'});if(!r.ok)throw Error('Connection lost');const state=await r.json();if(state.instance && state.instance!==instance){window.location.reload();return;}render(state)}catch(e){el('notice').hidden=false;el('notice').textContent='App connection unavailable: '+e.message+' — This dashboard no longer has a working local server. Close this window and reopen Site Cycler.exe. If the problem returns, share app-diagnostics.log from the data folder.'}}
setInterval(refresh,1800);refresh();
const rulesFile=el('rulesFile');
el('rulesButton').addEventListener('click',()=>rulesFile.click());
rulesFile.addEventListener('change',async()=>{
 const file=rulesFile.files?.[0];if(!file)return;
 try{const r=await fetch('/api/import-rules',{method:'POST',headers:{'X-Site-Cycler-Token':token,'Content-Type':'application/json'},body:await file.text()});if(!r.ok)throw Error(await r.text());el('notice').hidden=true;await refresh()}
 catch(e){el('notice').textContent='Rules import: '+String(e.message||e);el('notice').hidden=false}
 finally{rulesFile.value=''}
});
el('addSiteForm').addEventListener('submit',async e=>{
 e.preventDefault();const url=el('addSiteURL').value.trim(),name=el('addSiteName').value.trim();if(!url||busyAction)return;
 busyAction=true;
 try{const r=await fetch('/api/action',{method:'POST',headers:{'Content-Type':'application/json','X-Site-Cycler-Token':token},body:JSON.stringify({type:'add_site',params:{url,name}})});const body=await r.json();if(!r.ok)throw Error(body.error||'Cannot add website');el('addSiteURL').value='';el('addSiteName').value='';el('notice').hidden=true;await refresh()}
 catch(e){el('notice').textContent='Add website: '+String(e.message||e);el('notice').hidden=false}
 finally{busyAction=false}
});
