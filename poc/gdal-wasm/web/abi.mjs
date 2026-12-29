// 直接交给同一浏览器的 core WebAssembly API，省去胶接，仅检查兼容性。
import {readFileSync} from 'node:fs'
import {resolve} from 'node:path'
import {chromium} from 'playwright'
const executablePath=resolve('.lab/chrome/chrome-headless-shell-linux64/chrome-headless-shell')
const browser=await chromium.launch({executablePath, headless:true})
try {
  const context=await browser.newContext({offline:true})
  const page=await context.newPage()
  for (const path of ['web/dist/gdal3WebAssembly.wasm','.lab/extension-gdal-standalone-wasi/dist/gdal.wasm']) {
    const bytes=readFileSync(path)
    await page.evaluate(n=>{window.bytes=new Uint8Array(n)},bytes.length)
    for (let i=0;i<bytes.length;i+=2**20) {
      await page.evaluate(([i,b64])=>window.bytes.set(Uint8Array.fromBase64(b64),i),
        [i,bytes.subarray(i,i+2**20).toString('base64')])
    }
    const result=await page.evaluate(async()=>{
      try {
        const module=await WebAssembly.compile(window.bytes)
        const imports=WebAssembly.Module.imports(module)
        return {core:true,imports:imports.length,first:imports[0]}
      } catch (e) {return {core:false,error:String(e)}}
    })
    console.log(JSON.stringify({browser:browser.version(),path,...result}))
  }
} finally {await browser.close()}
