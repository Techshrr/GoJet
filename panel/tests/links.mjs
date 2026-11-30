import {chromium} from 'playwright-core';
import assert from 'node:assert/strict';
import {runtime as exec} from './runtime.mjs';
import {mkdir,writeFile} from 'node:fs/promises';
const origin='https://www.linketic.test:11443';
const out='artifacts/panel';await mkdir(out,{recursive:true});
const inside=(...args)=>exec('docker',['exec','linketic-ci',...args],{encoding:'utf8'});
function sql(query){return JSON.parse(exec('docker',['exec','-i','linketic-ci','php8.3'],{input:`<?php $d=json_decode(file_get_contents('/var/lib/linketic/private/mysql.json'),true);$db=new PDO('mysql:unix_socket=/run/mysqld/mysqld.sock;dbname=gojet','root',$d['password'],[PDO::ATTR_ERRMODE=>PDO::ERRMODE_EXCEPTION]);$q=$db->query(base64_decode('${Buffer.from(query).toString('base64')}'));echo json_encode($q->columnCount()?$q->fetchAll(PDO::FETCH_ASSOC):[]);`,encoding:'utf8'}));}
async function until(check,label,timeout=45000){const end=Date.now()+timeout;while(Date.now()<end){const result=await check();if(result)return result;await new Promise(r=>setTimeout(r,500));}throw Error('Timed out: '+label);}
const browser=await chromium.launch({args:['--no-proxy-server','--host-resolver-rules=MAP www.linketic.test 127.0.0.1']});
const context=await browser.newContext({viewport:{width:1366,height:1000}});const page=await context.newPage();const errors=[];const apiFailures=[];
page.on('pageerror',e=>errors.push(e.message));
await context.route('https://challenges.cloudflare.com/turnstile/v0/api.js*',r=>r.fulfill({contentType:'application/javascript',body:`window.turnstile={render:(el,o)=>{(typeof el==='string'?document.querySelector(el):el).textContent='Security verification fixture';o.callback('ci-auth-'+crypto.randomUUID());return 'ci';},remove:()=>{},reset:()=>{}};`}));
let collection,link;
async function get(path){const r=await page.request.get(origin+path);assert.equal(r.status(),200,path);return r.json();}
async function mutate(path,method,data){return page.evaluate(async({path,method,data})=>{const me=await(await fetch('/api/me')).json();const r=await fetch(path,{method,headers:{'Content-Type':'application/json','X-CSRF-Token':me.csrf_token},body:JSON.stringify(data)});return {status:r.status,data:await r.json()};},{path,method,data});}
const risk=async id=>(await get(collection+'/'+id+'/risk')).state;
async function redirect(code){const r=await page.request.get(origin+'/'+code,{maxRedirects:0});return {status:r.status(),location:r.headers().location};}
const noRedirect=r=>assert(!r.location&&![301,302,303,307,308].includes(r.status),'unchecked link redirected: '+JSON.stringify(r));
async function create(code,destination){const r=await mutate(collection,'POST',{hostname:'www.linketic.test',domain_kind:'official',code,title:code,primary_destination:destination,redirect_status:302,routing:[],ab:[],utm:{},access:{},expires_at:null,click_limit:null,one_time:false,change_reason:'Business acceptance'});assert.equal(r.status,201,JSON.stringify(r));return r.data;}
async function update(record,patch){const data=Object.fromEntries(['hostname','domain_kind','code','title','primary_destination','redirect_status','status','routing','ab','utm','expires_at','click_limit','one_time'].map(k=>[k,record[k]??null]));const r=await mutate(collection+'/'+record.id,'PATCH',{...data,...patch,access:{},expected_version:record.version,change_reason:'Business acceptance update'});assert.equal(r.status,200,JSON.stringify(r));return r.data;}
try {
 await page.goto(origin+'/login');await page.getByText('Security verification fixture',{exact:true}).waitFor();await page.getByLabel('Email',{exact:true}).fill('customer@example.com');await page.getByLabel('Password',{exact:true}).fill('Customer-test-password-2026!updated');await page.getByRole('button',{name:'Sign in',exact:true}).click();await page.waitForURL(origin+'/app');page.on('response',r=>{if(new URL(r.url()).pathname.startsWith('/api/')&&r.status()>=400)apiFailures.push(r.status()+' '+new URL(r.url()).pathname);});
 await page.goto(origin+'/app/links/new');await page.getByLabel('Destination URL',{exact:true}).fill('https://www.google.com/');await page.getByLabel('Hostname',{exact:true}).fill('www.linketic.test');await page.getByLabel('Custom code',{exact:true}).fill('business-clean');await page.getByLabel('Title',{exact:true}).fill('Business acceptance');
 // A committed link must survive the scan worker being unavailable at creation.
 inside('supervisorctl','stop','operationsmonitor');
 const created=page.waitForResponse(r=>r.request().method()==='POST'&&/\/api\/workspaces\/[^/]+\/links$/.test(new URL(r.url()).pathname));
 await page.getByRole('button',{name:'Create link',exact:true}).click();const response=await created;assert.equal(response.status(),201,await response.text());link=await response.json();collection=new URL(response.url()).pathname;
 assert.deepEqual(link.routing,[]);assert.deepEqual(link.ab,[]);await page.waitForURL(origin+'/app/links/'+link.id);await page.getByLabel('Title',{exact:true}).waitFor();assert.equal(await risk(link.id),'missing');noRedirect(await redirect(link.code));
 // Reproduce persisted panel.4 records, including their immutable history payload.
 sql(`UPDATE links SET routing_json=CAST('null' AS JSON),ab_json=CAST('null' AS JSON) WHERE id=${link.id}`);
 const legacy=await get(collection+'/'+link.id);assert.deepEqual(legacy.routing,[]);assert.deepEqual(legacy.ab,[]);
 await page.reload();
 for(const tab of ['Overview','Analytics','Routing','A/B Test','UTM','Access','QR','Settings','History']){
  await page.getByRole('tab',{name:tab,exact:true}).click();await page.getByRole('tabpanel').waitFor();
  if(tab==='Routing'){await page.getByRole('button',{name:'Add routing rule',exact:true}).click();await page.getByLabel('Rule ID',{exact:true}).waitFor();await page.getByRole('button',{name:'Remove rule',exact:true}).click();}
  if(tab==='A/B Test'){await page.getByRole('button',{name:'Add variant',exact:true}).click();await page.getByLabel('Variant ID',{exact:true}).waitFor();await page.getByRole('button',{name:'Remove variant',exact:true}).click();}
 }
 // Mixed-version API compatibility: the browser must tolerate legacy null arrays too.
 await page.route('**'+collection+'/'+link.id,async route=>{if(route.request().method()!=='GET')return route.continue();const r=await route.fetch();const data=await r.json();await route.fulfill({response:r,json:{...data,routing:null,ab:null}});});
 await page.reload();await page.getByRole('tab',{name:'Routing',exact:true}).click();await page.getByRole('button',{name:'Add routing rule',exact:true}).waitFor();await page.getByRole('tab',{name:'A/B Test',exact:true}).click();await page.getByRole('button',{name:'Add variant',exact:true}).waitFor();await page.unroute('**'+collection+'/'+link.id);
 inside('supervisorctl','start','operationsmonitor');await until(async()=>await risk(link.id)==='allow','automatic scan and Redis projection');
 const allowed=await redirect(link.code);assert.equal(allowed.status,302);assert.equal(allowed.location,'https://www.google.com/');
 const scanCount=()=>Number(sql(`SELECT COUNT(*) n FROM destination_risk_scans WHERE link_id=${link.id}`)[0].n);assert.equal(scanCount(),1);await new Promise(r=>setTimeout(r,4500));assert.equal(scanCount(),1,'reconciliation duplicated completed scan');
 await page.reload();await page.getByLabel('Title',{exact:true}).fill('Saved link title');const saved=page.waitForResponse(r=>r.request().method()==='PATCH'&&new URL(r.url()).pathname===collection+'/'+link.id);await page.getByRole('button',{name:'Save changes',exact:true}).click();assert.equal((await saved).status(),200);assert.equal((await get(collection+'/'+link.id)).title,'Saved link title');await page.getByText('Safety check passed.',{exact:false}).waitFor();await page.evaluate(()=>window.scrollTo(0,0));await page.evaluate(()=>new Promise(requestAnimationFrame));await page.screenshot({path:out+'/link-detail-desktop.png',fullPage:true});
 await page.setViewportSize({width:390,height:844});await page.locator('[data-shell][data-viewport="mobile"]').first().waitFor();assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'mobile link details overflow');await page.evaluate(()=>window.scrollTo(0,0));await page.evaluate(()=>new Promise(requestAnimationFrame));await page.screenshot({path:out+'/link-detail-mobile.png',fullPage:true});await page.setViewportSize({width:1366,height:1000});
 // Target edits cannot reuse the previous allow decision.
 inside('supervisorctl','stop','operationsmonitor');link=await update(await get(collection+'/'+link.id),{primary_destination:'https://www.google.com/malware'});assert.equal(await risk(link.id),'missing');noRedirect(await redirect(link.code));inside('supervisorctl','start','operationsmonitor');await until(async()=>await risk(link.id)==='block','malware block');noRedirect(await redirect(link.code));
 // A/B destinations are included even when the primary URL is clean.
 const ab=await create('business-ab','https://www.google.com/');const abUpdated=await update(ab,{ab:[{id:'bad',destination:'https://www.google.com/malware',weight:50,enabled:true},{id:'good',destination:'https://www.google.com/',weight:50,enabled:true}]});await until(async()=>await risk(abUpdated.id)==='block','A/B malware block');noRedirect(await redirect(ab.code));
 // Provider outage remains closed, then recovers through automatic rescan.
 inside('supervisorctl','stop','webrisk');const outage=await create('business-outage','https://www.google.com/');await until(async()=>await risk(outage.id)==='review','provider outage');noRedirect(await redirect(outage.code));inside('supervisorctl','start','webrisk');
 sql(`UPDATE destination_risk_decisions SET decided_at=UTC_TIMESTAMP()-INTERVAL 2 MINUTE WHERE link_id=${outage.id}`);await until(async()=>await risk(outage.id)==='allow','provider recovery');assert.equal((await redirect(outage.code)).status,302);
 // Loopback/metadata target URLs cannot be made safe by a successful adapter connection.
 const privateLink=await create('business-private','http://169.254.169.254/latest/meta-data/');await until(async()=>['review','block'].includes(await risk(privateLink.id)),'private target refused');noRedirect(await redirect(privateLink.code));
 // Refresh an expiring allow decision without changing the link or the policy.
 const previous=Number(sql(`SELECT MAX(id) id FROM destination_risk_decisions WHERE link_id=${outage.id}`)[0].id);sql(`UPDATE destination_risk_decisions SET decided_at=UTC_TIMESTAMP()-INTERVAL 14 MINUTE,valid_until=UTC_TIMESTAMP()+INTERVAL 20 SECOND WHERE id=${previous}`);await until(()=>Number(sql(`SELECT MAX(id) id FROM destination_risk_decisions WHERE link_id=${outage.id}`)[0].id)>previous,'expiry renewal');assert.equal(await risk(outage.id),'allow');
 assert.deepEqual(errors,[]);assert.deepEqual(apiFailures,[]);await writeFile(out+'/links.json',JSON.stringify({passed:true,real_database:true,real_worker:true,real_tls_adapter:true,external_google_protocol_fixture:true,live_google:false,create_via_browser:true,legacy_null:true,all_detail_tabs:true,save_via_browser:true,no_api_errors:true,mobile:true,automatic_scan:true,worker_restart_backfill:true,no_duplicate_scans:true,clean_redirect:true,target_change_invalidates:true,malware_block:true,ab_malware_block:true,provider_failure_closed:true,provider_recovery:true,private_target_refused:true,expiring_decision_renewed:true},null,2));
} catch(error){await page.screenshot({path:out+'/links-failure.png',fullPage:true}).catch(()=>{});const body=await page.locator('body').innerText().catch(()=> '');await writeFile(out+'/links-failure.txt',String(error)+'\n'+body);console.error(String(error),body);throw error;}
finally {for(const name of ['operationsmonitor','webrisk'])try{inside('supervisorctl','start',name)}catch{}await browser.close();}
