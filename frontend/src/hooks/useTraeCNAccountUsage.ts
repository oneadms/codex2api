import { useEffect, useState } from 'react'
import { api } from '../api'
import type { TraeCNAccountUsage } from '../types'
import { getErrorMessage } from '../utils/error'

export function useTraeCNAccountUsage(ids: number[], revision: number) {
  const [accountUsage, setAccountUsage] = useState<Record<number, TraeCNAccountUsage>>({})
  const [usageError, setUsageError] = useState('')
  // 实时并发每秒更新账号对象；只有翻页或刷新才需重拉美元统计。
  const key = ids.join(',')
  useEffect(() => {
    if (!key) return
    const page = key.split(',').map(Number)
    const controller = new AbortController()
    let busy = false
    const load = async () => {
      if (document.hidden || busy) return
      busy = true
      try {
        const data = await api.getTraeCNAccountUsage(page, controller.signal)
        if (!controller.signal.aborted) { setAccountUsage(data.accounts); setUsageError('') }
      } catch (err) {
        if (!controller.signal.aborted) { setAccountUsage({}); setUsageError(getErrorMessage(err)) }
      } finally { busy = false }
    }
    void load()
    const timer = window.setInterval(load, 60_000)
    document.addEventListener('visibilitychange', load)
    return () => {
      controller.abort()
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', load)
    }
  }, [key, revision])
  return { accountUsage, usageError }
}
