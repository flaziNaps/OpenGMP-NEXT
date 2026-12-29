/// <reference lib="webworker" />
export {}
interface Module {
  WORKERFS: unknown
  FS: {
    mount(type: unknown, opts: {files: File[]}, path: string): void
    unmount(path: string): void
    unlink(path: string): void
    readFile(path: string): Uint8Array<ArrayBuffer>
  }
  HEAPU32: Uint32Array
  _malloc(size: number): number
  stringToUTF8(s: string, ptr: number, n: number): void
  ccall(name: string, result: string, types: string[], args: (number|string)[]): number
  _GDALClose(ds: number): number
  _GDALDEMProcessingOptionsNew(ptr: number, options: number): number
  _GDALDEMProcessingOptionsFree(ptr: number): void
}
interface Details {
  driverShortName: string
  size: number[]
  geoTransform: number[]
  coordinateSystem?: {wkt: string}
  bands: {unit?: string, type: string, scale?: number, offset?: number, noDataValue?: number}[]
}
declare function initGdalJs(opts: object): Promise<{
  Module: Module
  gdalinfo(dataset: {pointer: number}): Promise<Details>
}>
const ctx = self as unknown as DedicatedWorkerGlobalScope
const options = ['-of', 'GTiff', '-b', '1', '-alg', 'Horn', '-s', '1']
const now = () => performance.now()
const error = (e: unknown) => ctx.postMessage({error: String(e)})
async function boot() {
  const begin = now()
  importScripts('/gdal3.js')
  const gdal = await initGdalJs({path:'/', useWorker:false,
    env:{GDAL_NUM_THREADS:'1', GDAL_CACHEMAX:'64', PROJ_NETWORK:'OFF'}})
  const m = gdal.Module
  const loadMs = now() - begin
  // 参数在本 Worker 的所有计算中保持不变，字符串和指针表随 Worker 一起释放。
  function argv(values: string[]) {
    const ptrs = values.map(s => {
      const p = m._malloc(s.length + 1)
      m.stringToUTF8(s, p, s.length + 1)
      return p
    })
    const ptr = m._malloc((values.length+1)*4)
    m.HEAPU32.set([...ptrs, 0], ptr/4)
    return ptr
  }
  const args = argv(options)
  const drivers = argv(['GTiff'])
  const path = '/output/slope.tif'
  async function slope(file: File) {
    const t0 = now()
    if (file.size > 1150 * 1024**2) throw Error('文件超过实验保护上限')
    // 固定挂载名，只启用 GTiff，避免按用户文件名或其他驱动解析外部引用。
    m.FS.mount(m.WORKERFS, {files:[new File([file], 'dem.tif')]}, '/input')
    let ds = 0, opts = 0, result = 0
    try {
      ds = m.ccall('GDALOpenEx', 'number', ['string','number','number','number','number'],
        ['/input/dem.tif', 2, drivers, 0, 0])
      if (!ds) throw Error('无法打开 GeoTIFF')
      const info = await gdal.gdalinfo({pointer:ds})
      const wkt = info.coordinateSystem?.wkt ?? ''
      const t = info.geoTransform
      const band = info.bands[0]
      const [w,h] = info.size
      if (info.driverShortName !== 'GTiff' || info.bands.length !== 1 ||
          band.type !== 'Float32' || band.unit !== 'm' || band.noDataValue !== -9999 ||
          (band.scale ?? 1) !== 1 || (band.offset ?? 0) !== 0 ||
          !wkt.startsWith('PROJCRS[') || !/AXIS\[[\s\S]*LENGTHUNIT\["metre",1[\],]/.test(wkt) ||
          !t || !t.every(Number.isFinite) || t[1]<=0 || t[5]>=0 || t[2]!==0 || t[4]!==0 ||
          w<3 || h<3 || w>16384 || h>16384) throw Error('不符合米制 DEM 输入要求或超出 16384 像元边长')
      ctx.postMessage({stage:'正在计算坡度并写入 GeoTIFF'})
      const t1 = now()
      opts = m._GDALDEMProcessingOptionsNew(args, 0)
      if (!opts) throw Error('参数无效')
      result = m.ccall('GDALDEMProcessing', 'number',
        ['string','number','string','number','number','number'], [path, ds, 'slope', 0, opts, 0])
      if (!result) throw Error('坡度运算失败')
      const rc = m._GDALClose(result)
      result = 0
      if (rc) throw Error('输出关闭失败')
      const t2 = now()
      const bytes = m.FS.readFile(path)
      m.FS.unlink(path)
      const end = now()
      const report = {tool:'terrain.slope', version:'0.1', gdal:'3.8.4', options, edges:false,
        unit:'degree', name:file.name, inputBytes:file.size, size:info.size, transform:t,
        crs:wkt.split('"')[1], wkt, nodata:band.noDataValue, outputBytes:bytes.length,
        loadMs, openMs:t1-t0, computeWriteMs:t2-t1, exportMs:end-t2, totalMs:end-t0,
        linearBytes:m.HEAPU32.buffer.byteLength}
      ctx.postMessage({report, bytes}, [bytes.buffer])
    } finally {
      if (result) m._GDALClose(result)
      if (opts) m._GDALDEMProcessingOptionsFree(opts)
      if (ds) m._GDALClose(ds)
      m.FS.unmount('/input')
    }
  }
  ctx.onmessage = e => slope(e.data).catch(error)
  ctx.postMessage({ready:true})
}
boot().catch(error)
