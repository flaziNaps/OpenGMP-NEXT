const file = document.querySelector<HTMLInputElement>('#file')!
const start = document.querySelector<HTMLButtonElement>('#start')!
const cancel = document.querySelector<HTMLButtonElement>('#cancel')!
const state = document.querySelector<HTMLOutputElement>('#state')!
const info = document.querySelector('#info')!
const tif = document.querySelector<HTMLAnchorElement>('#tif')!
const json = document.querySelector<HTMLAnchorElement>('#json')!
let worker: Worker | undefined
let ready = false
let timer: number

function clearResult() {
  for (const link of [tif, json]) {
    if (link.href) URL.revokeObjectURL(link.href)
    link.removeAttribute('href')
    link.hidden = true
  }
  info.textContent = ''
}
function stop(message: string) {
  clearTimeout(timer)
  worker?.terminate()
  worker = undefined
  ready = false
  clearResult()
  file.disabled = false
  file.value = ''
  start.disabled = cancel.disabled = true
  state.value = message
}
function init() {
  state.value = '正在初始化 GDAL…'
  const current = new Worker(new URL('./worker.ts', import.meta.url))
  worker = current
  cancel.disabled = false
  timer = window.setTimeout(() => stop('初始化超时'), 90000)
  current.onerror = e => { if (worker === current) stop('加载失败 · ' + e.message) }
  current.onmessage = ({data}) => {
    if (worker !== current) return
    if (data.error) return stop('失败 · ' + data.error)
    if (data.stage) {
      state.value = data.stage
      return
    }
    clearTimeout(timer)
    if (data.ready) {
      state.value = '已就绪'
    } else {
      const report = JSON.stringify(data.report, null, 2)
      tif.href = URL.createObjectURL(new Blob([data.bytes], {type:'image/tiff'}))
      json.href = URL.createObjectURL(new Blob([report], {type:'application/json'}))
      tif.hidden = json.hidden = false
      const r = data.report
      state.value = '已完成'
      info.textContent = [r.name, r.crs, r.size.join(' × ') + ' · Float32 · m',
        '网格 ' + r.transform.join(', '), 'NoData ' + r.nodata,
        '初始化 ' + r.loadMs.toFixed(1) + ' ms · 处理 ' + r.totalMs.toFixed(1) + ' ms',
        'WASM 线性内存容量 ' + (r.linearBytes / 1048576).toFixed(1) + ' MiB',
        '输出 ' + r.outputBytes + ' 字节'].join('\n')
    }
    ready = true
    file.disabled = false
    start.disabled = !file.files?.length
  }
}
file.onchange = () => {
  clearResult()
  if (!worker) init()
  if (ready) state.value = '已就绪'
  start.disabled = !ready || !file.files?.length
}
start.onclick = () => {
  clearResult()
  ready = false
  file.disabled = start.disabled = true
  state.value = '正在打开文件'
  timer = window.setTimeout(() => stop('计算超时'), 300000)
  worker!.postMessage(file.files![0])
}
cancel.onclick = () => stop('已取消')
window.addEventListener('pagehide', () => stop('已释放'))
init()
