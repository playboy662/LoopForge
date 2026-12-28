// No general command, JavaScript, upload or URL operation is exposed to the planner.
const {chromium}=require('/usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core')
const assert=require('node:assert/strict')
const hash=x=>require('node:crypto').createHash('sha256').update(x).digest('hex')
const pause=ms=>new Promise(resolve=>setTimeout(resolve,ms))
async function verify({port,actions,read,expected,restarted,criterion,query,confirmations},lock) {
 const origin='http://127.0.0.1:'+port
 const allowed=url=>new URL(url).origin===origin&&!new URL(url).username&&!new URL(url).password
 const browser=await chromium.launch({executablePath:'/usr/bin/chromium',headless:true,args:['--disable-dev-shm-usage','--disable-background-networking','--disable-gpu']})
 try{
 const ctx=await browser.newContext({serviceWorkers:'block',acceptDownloads:false,viewport:{width:1280,height:850}})
 const requests=[], assertions=[], errors=[]
 const series=criterion.series
 const boundReads=new Map()
 let allowedWrite,written
 const recovery=criterion.mode==='change'&&/^POST \/[^ ?#\\\s]+ 503$/.test(criterion.response)
 const path=recovery&&criterion.response.split(' ')[1]
 const writes=[],draft=[]
 let permit=false,proof,button,submitted
 if(recovery){
 assert(!restarted&&criterion.inputs[0]?.trim()&&read&&new URL(read,origin).pathname===path)
 proof={read,counts:[]}
 }
 await ctx.route('**/*',route=>{
 const req=route.request()
 if(!allowed(req.url())||!['GET','HEAD','POST','PUT','PATCH','DELETE','OPTIONS'].includes(req.method())){
 errors.push('blocked request');return route.abort()
 }
 if((series||restarted||criterion.mode==='unchanged')&&!['GET','HEAD','OPTIONS'].includes(req.method())){
 if(!allowedWrite||req.method()!==allowedWrite.method||req.url()!==allowedWrite.url||req.redirectedFrom()){
 errors.push('unexpected write');return route.abort()
 }
 written=req
 allowedWrite=null
 }
 if(recovery&&!['GET','HEAD','OPTIONS'].includes(req.method())){
 if(!permit||req.method()!=='POST'||req.url()!==origin+path||!req.postDataBuffer()){
 errors.push('unexpected write');return route.abort()
 }
 permit=false
 writes.push(req)
 }
 return route.continue()
 })
 await ctx.routeWebSocket('**/*',ws=>{errors.push('socket');ws.close()})
 ctx.on('requestfailed',()=>errors.push('failed request'))
 ctx.on('response',r=>{const path=new URL(r.url()).pathname;requests.push([r.request().method(),boundReads.get(r.request())??path,r.status()].join(' '))})
 const tabs=[]
 ctx.on('page',p=>{
 p.on('pageerror',()=>errors.push('page error'))
 p.on('popup',()=>errors.push('popup'))
 p.on('download',()=>errors.push('download'))
 p.on('framenavigated',f=>{if(!allowed(f.url()))errors.push('navigation')})
 })
 async function open(){
 const p=await ctx.newPage()
 p.setDefaultTimeout(5000)
 const res=await p.goto(origin+'/')
 assert(res&&res.ok())
 tabs.push(p)
 return p
 }
 let p=await open()
 const contains=x=>Array.isArray(x)?x.some(contains):x&&typeof x==='object'?Object.values(x).some(contains):x===expected
 async function readData(){
 const u=new URL(read,origin)
 assert(allowed(u.href)&&read.startsWith('/')&&!read.startsWith('//')&&!u.hash)
 const res=await ctx.request.get(u.href,{maxRedirects:0,timeout:5000})
 assert(res.ok())
 if(recovery)assert.equal(res.status(),200)
 return res.json()
 }
 async function collection(count){
 const data=await readData()
 const rows=Array.isArray(data)?data:data.items
 assert(Array.isArray(rows)&&rows.length===count)
 if(!Array.isArray(data))assert.equal(data.total,count)
 proof.counts.push(rows.length)
 if(count){
 for(const [key,value] of Object.entries(submitted))assert.deepEqual(rows[0][key],value)
 const values=Object.values(rows[0])
 proof.row=criterion.inputs.map(x=>{
 const i=values.indexOf(x)
 assert(i>=0)
 return values.splice(i,1)[0]
 })
 }
 requests.push('READ '+read+' 200')
 return hash(JSON.stringify(data))
 }
 async function submit(l,status){
 assert.equal(writes.length,status===503?0:1)
 permit=true
 const [res]=await Promise.all([p.waitForResponse(r=>r.request()===writes.at(-1)),l.click()])
 assert.equal(res.status(),status)
 assert.equal(errors.length,0)
 const body=writes.at(-1).postDataBuffer()
 submitted=JSON.parse(body.toString())
 const values=Object.values(submitted)
 for(const x of criterion.inputs){
 const i=values.indexOf(x)
 assert(i>=0)
 values.splice(i,1)
 }
 if(status===503){
 const data=await res.json()
 proof.code=data.code??data.error
 proof.body=hash(body)
 }else{
 proof.retryBody=hash(body)
 assert.equal(proof.body,proof.retryBody)
 }
 }
 const shot=async()=>(await p.screenshot({type:'jpeg',quality:55})).toString('base64')
 // Multi-item checks use a reviewed row projection. Never persist raw payloads,
 // cookies or request headers. The browser and direct read must both match.
 async function runSeries(){
 const {key,checks}=series
 const operations=[],inputs=[],reads=[]
 const css=(selector,parent=p)=>{
 assert(typeof selector==='string'&&selector.length>0&&selector.length<=240&&!selector.includes('>>'))
 return parent.locator('css='+selector)
 }
 const control=async selector=>{
 const l=css(selector)
 await l.waitFor({state:'visible'})
 assert(!await l.evaluate(e=>e.matches('input[type=file],input[type=password],iframe,object,embed,a[download]')))
 return l
 }
 const buttonText=async l=>{
 assert(await l.evaluate(e=>e.matches('button,[role=button],input[type=submit],input[type=button]')))
 return l.evaluate(e=>(e.matches('input')?e.value:e.innerText).trim())
 }
 // Read a single visible record, never a collection of hits from the dialog.
 // Only the reviewed labeled form may span inline formatting elements.
 const visibleText=async (locator,button=null,labeled=false)=>locator.evaluate((root,{button,labeled})=>{
 const dialogs='dialog,[role=dialog],[role=alertdialog]'
 const visible=el=>!el.closest('[hidden],[aria-hidden=true]')&&el.checkVisibility({opacityProperty:true,visibilityProperty:true})
 if(button&&(!root.matches(dialogs)||button.closest(dialogs)!==root||root.querySelector(dialogs)||!visible(button)))return null
 const nodes=document.createTreeWalker(root,NodeFilter.SHOW_TEXT)
 let block,text='',parts=0
 for(let n=nodes.nextNode();n;n=nodes.nextNode()){
 const el=n.parentElement
 if(button&&el.closest('button,[role=button]'))continue
 if(n.data.trim()){
 const style=getComputedStyle(el)
 if(!visible(el)||(button&&style.textTransform!=='none')||
    style.color==='rgba(0, 0, 0, 0)'||style.webkitTextFillColor==='rgba(0, 0, 0, 0)')return null
 const range=document.createRange()
 range.selectNodeContents(n)
 if(![...range.getClientRects()].some(r=>r.width>0&&r.height>0&&document.elementFromPoint(r.x+r.width/2,r.y+r.height/2)===el))return null
 if(button){
 let row=el
 while(row!==root&&getComputedStyle(row).display==='inline'&&!row.matches('[role=row],[role=listitem]'))row=row.parentElement
 if(block&&block!==row)return null
 block=row
 parts++
 }
 }
 text+=n.data
 }
 if(!button)return root.innerText
 if(!parts||(!labeled&&parts!==1))return null
 return text.trim().replace(/[\t\n\r ]+/g,' ')
 },{button,labeled})
 const at=(body,path)=>path.split('.').reduce((obj,k)=>{
 assert(obj&&Object.hasOwn(obj,k))
 return obj[k]
 },body)
 const ok=body=>{
 assert(body&&typeof body==='object')
 if(series.successPath)assert.equal(at(body,series.successPath),true)
 if(Object.hasOwn(body,'success'))assert.equal(body.success,true)
 if(series.codePath)assert.equal(at(body,series.codePath),series.successCode)
 return body
 }
 const project=(body,x)=>{
 const rows=series.rowsPath?at(ok(body),series.rowsPath):body
 assert(Array.isArray(rows)&&rows.length<=1)
 if(series.countPath)assert.equal(at(body,series.countPath),rows.length)
 return rows.map(row=>{
 assert(row&&row[key]===x.row[key]&&row[series.idField]!=null&&/^[a-zA-Z0-9_-]+$/.test(String(row[series.idField])))
 const values=Object.fromEntries(Object.keys(x.row).map(k=>[k,row[k]]))
 return {id:String(row[series.idField]),values}
 })
 }
 const direct=async x=>{
 const u=new URL(x.read,origin)
 assert(allowed(u.href)&&u.pathname+u.search===x.read)
 const r=await ctx.request.get(u.href,{maxRedirects:0,timeout:5000})
 assert.equal(r.status(),200)
 requests.push('READ '+x.read+' 200')
 return project(await r.json(),x)
 }
 const idle=async()=>{
 await p.waitForLoadState('networkidle')
 assert.equal(errors.length,0)
 assert.equal(tabs.length,1)
 }
 await idle()
 if(!restarted){
 for(const [i,x] of checks.entries()){
 const before=await direct(x)
 const cancel=x.method==='CANCEL',remove=x.method==='DELETE'
 if(x.method==='POST')assert.equal(before.length,0)
 else if(cancel||remove||x.method==='GET')assert.deepEqual(before[0].values,x.row)
 else assert(before.length===1&&Object.keys(x.row).some(k=>k!==key&&before[0].values[k]!==x.row[k]&&actions[i].actions.some(a=>a.op==='fill'&&a.value===x.row[k])))
 const group=actions[i].actions
 let response='',label=series.query,confirmation
 for(const [j,a] of group.entries()){
 const l=await control(a.selector)
 if(a.op==='fill'){
 await l.fill(a.value)
 assert.equal(await l.inputValue(),a.value)
 inputs.push(a.value)
 }else if(a.op==='text'||a.op==='value'){
 assert.equal(a.op==='text'?await l.innerText():await l.inputValue(),a.value)
 }else{
 assert.equal(a.op,'click')
 if(j!==group.length-1){await l.click();continue}
 const target=await l.elementHandle()
 label=await buttonText(target)
 assert.equal(label,x.control)
 let dialog
 if(cancel||remove){
 assert(j>0)
 dialog=await control(actions[i].confirm)
 confirmation=await visibleText(dialog,target,!!x.confirmText)
 assert(confirmation&&confirmation===confirmations[i])
 }
 if(cancel){
 await target.click()
 await dialog.waitFor({state:'hidden'})
 }else{
 const path=x.read.split('?')[0]+(x.method==='POST'||x.bodyKey?'':'/'+before[0].id)
 allowedWrite={method:x.method,url:origin+path}
 const [r]=await Promise.all([p.waitForResponse(r=>r.request()===written),target.click()])
 assert(r.ok()&&r.status()===x.status&&!r.request().redirectedFrom())
 if(!remove||x.bodyKey){
 const body=JSON.parse(written.postData())
 for(const [k,v] of Object.entries(x.row))assert.equal(body[k],v)
 }
 if(r.status()!==204)ok(await r.json())
 response=x.method+' '+path+' '+r.status()
 }
 }
 }
 await idle()
 const after=await direct(x)
 if(remove)assert.equal(after.length,0)
 else assert.deepEqual(after[0].values,x.row)
 if(cancel||x.method==='GET')assert.deepEqual(before,after)
 if(before.length&&after.length)assert.equal(before[0].id,after[0].id)
 operations.push({key:x.row[key],control:label,confirmation,id:(before[0]??after[0]).id,before:hash(JSON.stringify(before)),after:hash(JSON.stringify(after)),response})
 }
 assert.deepEqual(inputs,criterion.inputs)
 }
 const split=restarted?0:requests.length
 if(!restarted){
 assert.equal(p.url(),origin+'/')
 const r=await p.reload()
 assert(r&&r.status()===200&&r.url()===origin+'/'&&!r.request().redirectedFrom())
 await idle()
 }
 for(const x of checks){
 const field=await control(query.input)
 await field.fill(x.row[key])
 assert.equal(await field.inputValue(),x.row[key])
 const button=await control(query.button)
 assert.equal(await buttonText(button),series.query)
 const search=new URL(x.read,origin)
 search.searchParams.sort()
 // Only a fresh GET initiated by this click can supply the row.
 const same=req=>{
 const u=new URL(req.url());u.searchParams.sort()
 if(req.method()!=='GET'||u.href!==search.href||req.redirectedFrom())return false
 boundReads.set(req,x.read)
 return true
 }
 const [req]=await Promise.all([p.waitForRequest(same),button.click()])
 const r=await req.response()
 assert(r&&r.status()===200)
 const seen=project(await r.json(),x)
 await idle()
 const fresh=await direct(x)
 assert.deepEqual(seen,fresh)
 const rows=css(query.rows)
 const absent=x.method==='DELETE'
 assert.equal(await rows.count(),absent?0:1)
 assert.equal(fresh.length,absent?0:1)
 const page=[]
 let empty=''
 if(absent){
 empty=await visibleText(await control(query.empty))
 assert.equal(empty,series.empty)
 }else{
 assert(await rows.isVisible())
 const values={}
 for(const k of Object.keys(x.row)){
 const cell=css(query.cells[k],rows)
 assert(await cell.isVisible())
 values[k]=await visibleText(cell)
 }
 assert.deepEqual(values,x.row)
 assert.deepEqual(seen[0].values,x.row)
 page.push(values)
 }
 reads.push({read:x.read,page,json:seen.map(row=>row.values),count:fresh.length,empty,id:seen[0]?.id??''})
 assertions.push((restarted?'restart ':'refresh ')+x.read+' '+fresh.length)
 }
 const screenshot=await shot()
 await idle()
 assert(requests.length<=200&&requests.every(line=>/ 2\d\d$/.test(line)))
 const phase={stage:restarted?'restart':'refresh',requests:requests.slice(split),reads}
 const trace={operations,requests:requests.slice(0,split),phases:[phase]}
 return {observed:{...criterion,inputs},trace,requests,screenshot,assertions}
 }
 if(series)return await runSeries()
 const unchanged=criterion.mode==='unchanged'
 const observed={mode:criterion.mode,inputs:[]}
 let initial=null,intermediate,readBefore,readAfter,requestStart=-1
 const interaction=actions.findLast(a=>['fill','click','press','reload','tab'].includes(a.op))
 const result=actions.findLast(a=>['text','value'].includes(a.op))
 assert(result&&result.value===criterion.expected&&typeof result.selector==='string'&&result.selector.length<=240&&!result.selector.includes('>>'))
 const locate=()=>p.locator('css='+result.selector)
 const readVisible=async()=>!await locate().isVisible()?null:result.op==='text'?await locate().innerText():await locate().inputValue()
 if(!restarted){
 assert(interaction?.op==='click'&&actions.indexOf(interaction)<actions.indexOf(result))
 if(unchanged){
 await p.waitForLoadState('networkidle')
 initial=await readVisible()
 assert.equal(initial,expected)
 const data=await readData()
 assert(contains(data))
 readBefore=hash(JSON.stringify(data))
 const button=p.getByRole('button',{name:criterion.control,exact:true})
 assert.equal(await button.count(),0)
 }else if(read&&!recovery)assert(!contains(await readData()))
 }
 let interacted=false
 const consumed=new Set()
 for (const a of actions){
 assert(Object.keys(a).every(k=>['op','selector','value','method','path','status'].includes(k)||recovery&&a.op==='response'&&k==='code'))
 const {op,selector,value,method,path,status}=a
 if(op==='tab'){
 assert(Number.isInteger(value)&&value>=0&&value<=tabs.length&&value<3)
 p=tabs[value]||await open()
 continue
 }
 if(op==='response'){
 assert(typeof path==='string'&&path.startsWith('/')&&Number.isInteger(status)&&status>=200&&(status<500||status===503&&recovery))
 const match=[method,path,status].join(' ')
 if(status===503){
 assert(match===criterion.response&&requestStart>=0&&typeof a.code==='string'&&a.code.trim())
 assert.equal(proof.code,a.code)
 assertions.push('code '+proof.code)
 }
 const index=requests.findIndex((r,i)=>i>=0&&!consumed.has(i)&&r===match)
 assert(index>=0)
 consumed.add(index)
 assertions.push(match)
 continue
 }
 if(op==='reload'){await p.reload(); continue}
 assert(typeof selector==='string'&&selector.length>0&&selector.length<=240&&!selector.includes('>>'))
 const l=p.locator('css='+selector)
 if(op==='absent'){await l.waitFor({state:'detached'});assertions.push('absent '+selector);continue}
 await l.waitFor({state:'visible'})
 assert(!await l.evaluate(e=>e.matches('input[type=file],input[type=password],iframe,object,embed,a[download]')))
 switch(op){
 case 'click': {
 if(!restarted&&a===interaction){
 assert(await l.evaluate(e=>e.matches('button,[role=button],input[type=submit],input[type=button]')))
 observed.control=await l.evaluate(e=>(e.matches('input')?e.value:e.innerText).trim())
 assert.equal(observed.control,criterion.control)
 assert.deepEqual(observed.inputs,criterion.inputs)
 if(unchanged){
 assert(interacted&&p===tabs[0])
 intermediate=await shot()
 }else{
 initial=await readVisible()
 assert.notEqual(initial,criterion.expected)
 }
 requestStart=requests.length
 }
 if(recovery&&a===interaction){
 button=l
 await p.waitForLoadState('networkidle')
 readBefore=await collection(0)
 if(lock)await lock('lock')
 await submit(button,503)
 if(lock)await lock('release')
 }else await l.click()
 if(unchanged&&a===interaction)await l.waitFor({state:'hidden'})
 interacted=true
 break
 }
 case 'fill': assert(typeof value==='string'&&value.length<=512); await l.fill(value);assert.equal(await l.inputValue(),value);observed.inputs.push(value);if(recovery)draft.push(l);interacted=true;break
 case 'press': assert(['Tab','Enter','Escape','Space'].includes(value));await l.press(value);interacted=true;break
 case 'text':case 'value':case 'readonly':{
 let actual
 for(let i=0;i<50;i++){
 actual=op==='text'?await l.innerText():op==='value'?await l.inputValue():!await l.isEditable()
 if(actual===value)break
 await pause(80)
 }
 assert.equal(actual,value)
 if(op!=='readonly')assert(typeof value==='string'&&value.trim().length>0)
 assertions.push(op+' '+selector+' = '+JSON.stringify(actual));break
 }
 default:throw Error('unsupported action')
 }
 }
 assert(interacted||expected)
 assert(assertions.length>0&&assertions.some(x=>/^(text|value|readonly) /.test(x)))
 await p.waitForLoadState('networkidle')
 observed.expected=await readVisible()
 assert.equal(observed.expected,criterion.expected)
 if(!restarted){
 assert(requestStart>=0)
 if(criterion.response){
 observed.response=requests.slice(requestStart).find(x=>x===criterion.response)
 assert.equal(observed.response,criterion.response)
 assert(assertions.includes(observed.response))
 }
 }
 let fingerprint=''
 if(recovery){
 intermediate=await shot()
 readAfter=await collection(0)
 assert.equal(readBefore,readAfter)
 for(const [i,l] of draft.entries()){
 assert(await l.isVisible())
 assert.equal(await l.inputValue(),criterion.inputs[i])
 }
 assert.equal(await button.evaluate(e=>(e.matches('input')?e.value:e.innerText).trim()),criterion.control)
 assert.equal(errors.length,0)
 await submit(button,201)
 await p.waitForLoadState('networkidle')
 assert.equal(writes.length,2)
 assert.notEqual(await readVisible(),criterion.expected)
 proof.readRecovered=await collection(1)
 assertions.push('POST '+path+' 201')
 }else if(read){
 const data=await readData()
 if(unchanged){
 assert(!requests.some(x=>/^(POST|PUT|PATCH|DELETE) /.test(x)))
 readAfter=hash(JSON.stringify(data))
 assert.equal(readBefore,readAfter)
 }else if(!restarted){
 assert(requests.slice(requestStart).some(x=>/^(POST|PUT|PATCH) \S+ 2\d\d$/.test(x)))
 assert(actions.some(x=>x.op==='fill'&&x.value===expected))
 }else{
 assert(!requests.some(x=>/^(POST|PUT|PATCH|DELETE) /.test(x)))
 assert(actions.some(x=>['text','value'].includes(x.op)&&x.value===expected))
 }
 assert(typeof expected==='string'&&expected.trim().length>0&&contains(data))
 fingerprint=hash(JSON.stringify(data))
 assertions.push('GET '+read+' '+fingerprint)
 }
 const screenshot=await shot()
 for(const [i,r] of requests.entries())if(Number(r.split(' ').pop())>=400)assert(consumed.has(i))
 assert.equal(errors.length,0)
 assert(requests.length&&requests.length<=200)
 return {recovery:proof,screenshot,assertions,requests,fingerprint,observed,initial,intermediate,readBefore,readAfter}
 }finally{await browser.close()}
}
async function run(){
 const lines=require('node:readline').createInterface({input:process.stdin})[Symbol.asyncIterator]()
 const next=async()=> (await lines.next()).value
 const lock=async phase=>{
 process.stdout.write(phase+'\n')
 assert.equal(await next(),'ok')
 }
 return verify(JSON.parse(await next()),process.argv[1]==='sqlite'?lock:null)
}
run().then(result=>process.stdout.write(JSON.stringify(result))).catch(e=>{console.error(e.name,'failed verification');process.exit(1)})
