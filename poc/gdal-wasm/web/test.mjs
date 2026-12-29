import {chromium} from 'playwright'
import {serve} from './serve.mjs'
import {readFileSync,writeFileSync,appendFileSync,mkdirSync,statfsSync} from 'node:fs'
import {spawnSync} from 'node:child_process'
import {resolve} from 'node:path'
import assert from 'node:assert/strict'

const run = process.argv[2]
assert.match(run,/^[a-zA-Z0-9_-]+$/)
const folder = '.lab/'+run+'/web'
mkdirSync(folder)
const file = key => resolve('.lab/fixtures/'+key+'.tif')
const manifest = JSON.parse(readFileSync('.lab/fixtures/manifest.json'))
const server = await serve(0)
const url = 'http://127.0.0.1:'+server.address().port+'/'
const executablePath = resolve('.lab/chrome/chrome-headless-shell-linux64/chrome-headless-shell')
let browser
const audit = {requests:[],controls:[],headless:true}
try {
  browser = await chromium.launch({executablePath,headless:true})
  audit.version = browser.version()
  const context = await browser.newContext({acceptDownloads:true,serviceWorkers:'block'})
  let offline = false
  context.on('request', req => {
    audit.requests.push({method:req.method(),path:req.url().replace(url,'/'), offline})
  })
  const page = await context.newPage()
  page.on('pageerror', e=>console.error(e))
  page.on('console', msg=>console.log(msg.text().slice(0,350)))
  const cdp = await browser.newBrowserCDPSession()
  const memory = () => Number(readFileSync('/proc/meminfo','utf8').match(/MemAvailable:\s+(\d+)/)[1])*1024
  async function sample() {
    const {processInfo} = await cdp.send('SystemInfo.getProcessInfo')
    let rss=0,cpu=0
    for (const p of processInfo) {
      try {
        const status = readFileSync('/proc/'+p.id+'/status','utf8')
        rss += Number(status.match(/VmRSS:\s+(\d+)/)?.[1] ?? 0)
        cpu += p.cpuTime
      } catch (e) { if (e.code !== 'ENOENT') throw e }
    }
    return {rss,cpu}
  }
  const state = page.locator('#state')
  const select = async path => {
    // 浏览器可能不会为再次选择同一文件触发 change。
    await page.locator('#file').setInputFiles([])
    await page.locator('#file').setInputFiles(path)
    await page.waitForFunction(()=>/已就绪|失败|超时/.test(document.querySelector('output').value))
    assert.equal(await state.textContent(),'已就绪')
    assert(await page.locator('#tif').isHidden())
  }
  const start = () => page.locator('#start').click()
  async function finish() {
    await page.waitForFunction(()=>/已完成|失败|超时/.test(document.querySelector('output').value),null,{timeout:300000})
    return state.textContent()
  }
  async function save(id,path) {
    const [download] = await Promise.all([page.waitForEvent('download'),page.locator('#'+id).click()])
    await download.saveAs(path)
    await download.delete()
  }
  await page.goto(url)
  await page.waitForFunction(()=>/已就绪|失败|超时/.test(document.querySelector('output').value))
  assert.equal(await state.textContent(),'已就绪')
  audit.cutAfter = audit.requests.length
  await context.setOffline(true)
  offline = true
  for (const key of Object.keys(manifest).filter(k=>k!=='source')) {
    const repeats = ['M','S'].includes(key) ? 4 : 1
    for (let i=0; i<repeats; i++) {
      const disk = statfsSync(folder)
      assert(memory()>8*2**30 && disk.bavail*disk.bsize>8*2**30)
      const name = key+'-'+i
      const path = folder+'/'+name
      await select(file(key))
      const before = await sample()
      let peak=before.rss
      let busy=false
      const poll = setInterval(async()=>{
        if (busy) return
        busy=true
        try {
          peak=Math.max(peak,(await sample()).rss)
          if (peak>10*2**20 || memory()<4*2**30) await browser.close()
        } finally { busy=false }
      },50)
      const t0=performance.now()
      let seconds
      try {
        await start()
        assert.equal(await finish(),'已完成')
        await save('tif',path+'.tif')
        seconds=(performance.now()-t0)/1000
      } finally { clearInterval(poll) }
      const after=await sample()
      await save('json',path+'.json')
      const r=JSON.parse(readFileSync(path+'.json'))
      assert.equal(r.name,key+'.tif')
      if (key==='S' && !i) await page.screenshot({path:folder+'/offline.png',fullPage:true})
      const test=spawnSync('python3',['-c',`
from validate import *
import sys
from pathlib import Path
key, path, run = sys.argv[1:]
output = Path(path)
print(json.dumps(dict(input=digest(DATA/(key+".tif")),sha256=digest(output),bytes=output.stat().st_size,
                      check=verify(key,output,LAB/run/"native"/(key+"-0.tif")))))
`,key,path+'.tif',run],{encoding:'utf8',timeout:180000})
      assert.equal(test.status,0,test.stderr)
      const result=JSON.parse(test.stdout)
      const {loadMs,openMs,computeWriteMs,exportMs,totalMs,linearBytes}=r
      const row={run_id:run,route:'web',key,sample:i,file:name+'.tif',exit:0,seconds,
        rss_kib:Math.max(peak,after.rss),after_kib:after.rss,cpu:after.cpu-before.cpu,
        loadMs,openMs,computeWriteMs,exportMs,totalMs,linearBytes,...result}
      appendFileSync(folder+'/runs.jsonl',JSON.stringify(row)+'\n')
      console.log(name,seconds,result.check.passed)
      assert.equal(result.input,manifest[key].sha256)
      assert.equal(result.bytes,r.outputBytes)
      assert(result.check.passed)
      assert.equal(audit.requests.length,audit.cutAfter)
    }
  }
  await context.setOffline(false)
  offline=false
  for (const bad of [{name:'bad.tif',mimeType:'image/tiff',buffer:Buffer.from('bad')},resolve('.lab/source.tif')]) {
    await select(bad)
    await start()
    const message=await finish()
    assert.match(message,/失败/)
    assert(await page.locator('#tif').isHidden())
    audit.controls.push(message)
  }
  await select(file('L'))
  await start()
  await page.getByText('正在计算坡度并写入 GeoTIFF',{exact:true}).waitFor()
  await page.locator('#cancel').click()
  await page.waitForTimeout(500)
  assert.equal(await state.textContent(),'已取消')
  assert(await page.locator('#tif').isHidden() && await page.locator('#json').isHidden())
  audit.controls.push({cancel:'L',after:await sample()})
  await select(file('S'))
  await start()
  assert.equal(await finish(),'已完成')
  await save('tif',folder+'/recover.tif')
  const check=spawnSync('cmp',[folder+'/recover.tif',folder+'/S-0.tif'])
  assert.equal(check.status,0)
  audit.controls.push('recovery S matched')
  assert(audit.requests.every(r=>!r.offline && r.method==='GET' && /^\/(assets\/[\w-]+\.js|gdal3\.js|gdal3WebAssembly\.(data|wasm))?$/.test(r.path)))
  assert(audit.requests.some(r=>r.path.endsWith('.wasm')))
  assert.equal(readFileSync(folder+'/runs.jsonl','utf8').trim().split('\n').length,18)
  audit.passed=true
} finally {
  writeFileSync(folder+'/network.json',JSON.stringify(audit,null,2)+'\n')
  await browser?.close()
  server.close()
}
