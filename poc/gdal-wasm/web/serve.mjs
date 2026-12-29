import {createServer} from 'node:http'
import {readFileSync, readdirSync} from 'node:fs'
import {fileURLToPath} from 'node:url'

export function serve(port) {
  const root = fileURLToPath(new URL('dist/',import.meta.url))
  const assets = new Set(['/', '/gdal3.js', '/gdal3WebAssembly.data', '/gdal3WebAssembly.wasm',
    ...readdirSync(root+'assets').map(name => '/assets/'+name)])
  const types = {js:'application/javascript', wasm:'application/wasm', html:'text/html; charset=utf-8'}
  const server = createServer((req,res) => {
    if (req.method !== 'GET' || !assets.has(req.url)) return res.writeHead(404).end()
    const file = req.url === '/' ? 'index.html' : req.url.slice(1)
    res.setHeader('Content-Type',types[file.split('.').pop()] ?? 'application/octet-stream')
    res.setHeader('Content-Security-Policy', "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; form-action 'none'")
    res.end(readFileSync(root+file))
  })
  return new Promise((resolve,reject) => {
    server.on('error',reject)
    server.listen(port,'127.0.0.1',()=>resolve(server))
  })
}
if (process.argv[1] === fileURLToPath(import.meta.url)) {
  await serve(4173)
  console.log('http://127.0.0.1:4173/')
}
