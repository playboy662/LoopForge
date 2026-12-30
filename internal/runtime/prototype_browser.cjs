// One in-memory document per explicit open. Never listen on a port, mount the
// workspace, attach to CDP, accept a URL/selector/script, or follow a request.
'use strict'
const { chromium } = require('/usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core')
const { createHash } = require('node:crypto')
const { createInterface } = require('node:readline')
const url = 'https://prototype.invalid/index.html'
const csp = [
  "sandbox allow-scripts allow-same-origin allow-forms", "default-src 'none'",
  "script-src 'unsafe-inline'", "style-src 'unsafe-inline'", "img-src data:", "font-src data:",
  "connect-src 'none'", "form-action 'none'", "base-uri 'none'", "frame-ancestors 'none'",
  "frame-src 'none'", "object-src 'none'", "worker-src 'none'"
].join('; ')
const ref = {type:'integer', minimum:1}
const keys = ['Enter','Escape','Tab','Shift+Tab','Space','ArrowUp','ArrowDown','ArrowLeft','ArrowRight','Backspace']
const tools = [
  ['prototype_open','Open or reopen the latest fixed offline draft in a fresh context. Storage and refs reset. Retest after edits. No URL or file parameters.'],
  ['prototype_reload','Reload the unchanged fixed draft in the same page. Keeps viewport and browser storage, resets memory and refs. Compare documentId before and after. For edits use prototype_open.'],
  ['prototype_snapshot','Inspect visible text and fresh control references.'],
  ['prototype_click','Click a current control, including an in-page submit button.', {ref}],
  ['prototype_fill','Fill a text control or select an option by value. Synthetic data only.', {ref,value:{type:'string',maxLength:512}}],
  ['prototype_key','Press a single allowed key on the focused element.', {key:{type:'string',enum:keys}}],
  ['prototype_viewport','Resize this page without resetting browser storage.', {width:{type:'integer',minimum:240,maximum:3840},height:{type:'integer',minimum:200,maximum:2160}}],
  ['prototype_screenshot','Return a viewport PNG in memory. No output path.']
].map(([name,description,properties={}])=>({name,description,inputSchema:{
  type:'object',properties,required:name==='prototype_viewport'?['width']:Object.keys(properties),additionalProperties:false
}}))

let browser, ctx, page, sha, reloadPage, documentId, blocked=false, sequence=0, generation=0
const controls = new Map()
function requireSafe(ok) { if (!ok) throw Error('denied') }
async function open(bytes,digest) {
  requireSafe(bytes) // The transport checked the committed digest before handing over these bytes.
  // Reuse the private browser process and MCP channel, never the old context
  // or control refs. Monotonic refs prevent a stale click targeting a new DOM.
  if (ctx) await ctx.close()
  controls.clear()
  page=null
  sha=digest
  generation++
  if (!browser) browser=await chromium.launch({executablePath:'/usr/bin/chromium',headless:true,
    args:['--disable-background-networking','--disable-gpu','--disable-dev-shm-usage','--disable-extensions','--disable-sync']})
  ctx=await browser.newContext({serviceWorkers:'block',acceptDownloads:false,permissions:[],viewport:{width:1280,height:900}})
  blocked=false
  const active=ctx
  function deny() {
    if (ctx!==active) return
    blocked=true
    void active.close().catch(()=>{})
  }
  // One fixed response and main-frame commit per explicit navigation.
  // Keep the renderer's navigate veto active even during page.reload().
  let pending
  await ctx.route('**/*',async route=>{
    const request=route.request()
    if (pending && !pending.request && request.url()===url && request.method()==='GET' && request.isNavigationRequest() &&
        request.frame()===page.mainFrame() && !request.redirectedFrom()) {
      pending.request=request
      return route.fulfill({status:200,contentType:'text/html; charset=utf-8',body:bytes,
        headers:{'Content-Security-Policy':csp,'Cache-Control':'no-store','Referrer-Policy':'no-referrer'}})
    }
    await route.abort().catch(()=>{})
    deny()
  })
  await ctx.routeWebSocket('**/*',socket=>{void socket.close();deny()})
  page=await ctx.newPage()
  ctx.on('page',deny)
  page.setDefaultTimeout(3000)
  for (const event of ['frameattached','popup','download','filechooser','dialog','worker','crash']) page.on(event,deny)
  page.on('framenavigated',frame=>{
    if (!pending?.request || pending.committed || frame!==page.mainFrame() || frame.url()!==url) return deny()
    pending.committed=true
  })
  // CSP and the disconnected container are the security boundary. Fail even
  // on attempts Chromium suppresses before Playwright sees a network request.
  page.on('console',msg=>{
    if (msg.text()==='prototype-denied' || /not allowed to load local resource|blocked navigation|unsafe attempt to initiate navigation/i.test(msg.text())) deny()
  })
  await page.addInitScript(()=>{
    const reject=console.warn.bind(console,'prototype-denied')
    addEventListener('securitypolicyviolation',()=>reject(),true)
    for (const name of ['open','alert','confirm','prompt','print']) {
      Object.defineProperty(window,name,{value:()=>{reject();return null},writable:false,configurable:false})
    }
    window.navigation?.addEventListener('navigate',event=>{event.preventDefault(); reject()})
  })
  documentId=0
  async function load() {
    pending={}
    try {
      const response=documentId ? await page.reload({waitUntil:'load'}) : await page.goto(url,{waitUntil:'load'})
      requireSafe(pending.committed && response?.ok() && response.request()===pending.request)
      check()
      documentId++
    } catch (error) {
      deny()
      throw error
    } finally { pending=null }
  }
  await load()
  reloadPage=load
}
function check() {
  requireSafe(!blocked && page && !page.isClosed() && page.url()===url && ctx.pages().length===1 && page.frames().length===1)
}
async function snapshot() {
  for (const el of controls.values()) await el.dispose()
  controls.clear()
  const items=[]
  const matches=await page.locator('button,input,textarea,select,[role="button"],[role="tab"],[role="checkbox"],[role="option"],[contenteditable="true"],summary,[tabindex],a:not([href])').elementHandles()
  requireSafe(matches.length<=300)
  for (const el of matches) {
    if (!await el.isVisible() || !await el.isEnabled()) { await el.dispose(); continue }
    const info=await el.evaluate(e=>{
      if (e.closest('a[href],area[href],input[type=file],input[type=password]')) return null
      return {tag:e.localName,type:e.type,role:e.getAttribute('role'),
        label:(e.getAttribute('aria-label')||e.labels?.[0]?.innerText||e.innerText||e.placeholder||e.name||e.id||'').slice(0,120),
        value:typeof e.value==='string'?e.value.slice(0,128):undefined,checked:e.checked}
    })
    if (!info) { await el.dispose(); continue }
    controls.set(++sequence,el)
    items.push({ref:sequence,...info})
  }
  return {visibleText:(await page.locator('body').innerText()).slice(0,6000),controls:items}
}
async function action({name,arguments:a={}}, bytes, digest) {
  const tool=tools.find(t=>t.name===name)
  requireSafe(tool && a && typeof a==='object' && !Array.isArray(a))
  const required=tool.inputSchema.required
  requireSafe(Object.keys(a).every(k=>Object.hasOwn(tool.inputSchema.properties,k)) && required.every(k=>Object.hasOwn(a,k)))
  if (name==='prototype_open') {
    await open(bytes,digest)
  } else {
    check()
    requireSafe(sha===digest)
    if (name==='prototype_reload') {
      controls.clear()
      await reloadPage()
    } else if (name==='prototype_click' || name==='prototype_fill') {
      const el=controls.get(a.ref)
      requireSafe(el && await el.isVisible() && await el.isEnabled())
      const kind=await el.evaluate(e=>e.closest('a[href],area[href],input[type=file],input[type=password]')?'':e.localName)
      requireSafe(kind)
      if (name==='prototype_click') await el.click()
      else {
        requireSafe(typeof a.value==='string' && a.value.length<=512)
        if (kind==='select') await el.selectOption({value:a.value})
        else await el.fill(a.value)
      }
    } else if (name==='prototype_key') {
      requireSafe(keys.includes(a.key))
      await page.keyboard.press(a.key)
    } else if (name==='prototype_viewport') {
      requireSafe(Number.isInteger(a.width) && a.width>=240 && a.width<=3840 && (a.height===undefined || Number.isInteger(a.height) && a.height>=200 && a.height<=2160))
      await page.setViewportSize({width:a.width,height:a.height||900})
    }
  }
  await page.waitForTimeout(75)
  check()
  const result={sha256:sha,generation,documentId,action:name,ref:a.ref,key:a.key,viewport:page.viewportSize(),...await snapshot()}
  const content=[{type:'text',text:JSON.stringify(result)}]
  if (name==='prototype_screenshot') {
    const png=await page.screenshot({type:'png',timeout:3000})
    requireSafe(png.length<4*1024*1024)
    content.push({type:'image',mimeType:'image/png',data:png.toString('base64')})
  }
  check()
  return {content}
}
async function handle({rpc,digest}, bytes) {
  const response={jsonrpc:'2.0',id:rpc.id}
  switch(rpc.method) {
    case 'initialize':
      response.result={protocolVersion:rpc.params.protocolVersion,capabilities:{tools:{}},serverInfo:{name:'loopforge-prototype',version:'1.0.0'}}
      break
    case 'ping': response.result={}; break
    case 'tools/list': response.result={tools}; break
    case 'tools/call':
      try { response.result=await action(rpc.params,bytes,digest) }
      catch { response.result={isError:true,content:[{type:'text',text:'Prototype operation denied or failed. Check the fixed offline page, then use prototype_open for a fresh view. Do not claim success.'}]} }
      break
    default: response.error={code:-32601,message:'Method not available'}
  }
  process.stdout.write(JSON.stringify(response)+'\n')
}
async function run() {
  try {
    // The host sends bounded chunks. Only this resource-limited renderer
    // holds the contiguous Buffer required by Playwright. A partial or
    // stale transfer cannot navigate: the host must send a committing RPC,
    // and the renderer checks the digest before creating the context.
    let pending=null
    for await (const line of createInterface({input:process.stdin})) {
      const frame=JSON.parse(line)
      if (frame.prepare===true) {
        requireSafe(!pending && !browser)
        browser=await chromium.launch({executablePath:'/usr/bin/chromium',headless:true,
          args:['--disable-background-networking','--disable-gpu','--disable-dev-shm-usage','--disable-extensions','--disable-sync']})
        process.stdout.write(JSON.stringify({ready:true})+'\n')
        continue
      }
      if (Object.hasOwn(frame,'pageBytes')) {
        requireSafe(!pending && Number.isSafeInteger(frame.pageBytes) && frame.pageBytes>0)
        // A claimed file size is not a memory allocation request.
        pending={size:frame.pageBytes,used:0,chunks:[],hash:createHash('sha256')}
      } else if (Object.hasOwn(frame,'pageChunk')) {
        requireSafe(pending && typeof frame.pageChunk==='string')
        const b=Buffer.from(frame.pageChunk,'base64')
        requireSafe(b.length>0 && pending.used+b.length<=pending.size)
        pending.chunks.push(b)
        pending.hash.update(b)
        pending.used+=b.length
      } else if (frame.pageAbort===true) {
        pending=null
      } else {
        const opening=frame.rpc?.method==='tools/call' && frame.rpc.params.name==='prototype_open'
        requireSafe(opening ? pending && pending.used===pending.size : !pending)
        let bytes=null
        if (opening && pending.hash.digest('hex')===frame.digest) {
          // Playwright requires a complete body for this one fixed route.
          // Only allocate it after all bytes and the host's commit arrived.
          try { bytes=Buffer.concat(pending.chunks,pending.used) } catch {}
        }
        pending=null
        await handle(frame,bytes)
      }
    }
  } finally { if (browser) await browser.close() }
}
run().catch(()=>process.exit(1))
