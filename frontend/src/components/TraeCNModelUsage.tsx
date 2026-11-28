import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api } from '../api'
import type { TraeCNModelUsage } from '../types'
import Modal from './Modal'
import ModelLogo from './ModelLogo'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { getErrorMessage } from '../utils/error'

export function traeCNUsageUSD(value: number) {
  if (value > 0 && value < 0.000001) return '< $0.000001'
  return `$${value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: value > 0 && value < 1 ? 6 : 2 })}`
}

export default function TraeCNModelUsageModal({ catalog, onClose }: { catalog: string[]; onClose: () => void }) {
  const { t } = useTranslation()
  const [models, setModels] = useState<TraeCNModelUsage[] | null>(null)
  const [error, setError] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [points, setPoints] = useState('100')
  const amount = Number(points)
  const valid = points.trim() !== '' && Number.isFinite(amount) && amount >= 0
  const rows = useMemo(() => {
    const all = new Map((models ?? []).map(row => [row.model.toLowerCase(), row]))
    for (const model of catalog) {
      const key = model.toLowerCase()
      if (!all.has(key)) all.set(key, { model, requests: 0, account_usd: 0, samples: 0, sample_credits: 0, sample_usd: 0, usd_per_100_credits: null })
    }
    return [...all.values()]
  }, [catalog, models])
  useEffect(() => {
    const controller = new AbortController()
    setError('')
    setModels(null)
    api.getTraeCNModelUsage(controller.signal).then(data => {
      if (!controller.signal.aborted) setModels(data.models)
    }).catch(err => { if (!controller.signal.aborted) setError(getErrorMessage(err)) })
    return () => controller.abort()
  }, [refresh])

  return <Modal show title={t('traecn.modelConversion')} onClose={onClose} contentClassName="sm:max-w-[880px]" footer={
    <><Button variant="outline" onClick={() => setRefresh(n => n + 1)} disabled={!models && !error}>{t('common.refresh')}</Button>
      <Button onClick={onClose}>{t('common.close')}</Button></>
  }>
    <div className="space-y-4">
      <p className="text-sm text-muted-foreground">{t('traecn.conversionHint')}</p>
      <label className="flex items-center gap-3 text-sm font-medium">{t('traecn.estimateCredits')}
        <Input className="w-32 tabular-nums" type="number" min="0" step="any" value={points} onChange={e => setPoints(e.target.value)} />
      </label>
      {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : !models ? <p role="status">{t('common.loading')}</p> : !rows.length ?
        <p className="text-sm text-muted-foreground">{t('traecn.noModelUsage')}</p> :
        <Table>
          <TableHeader><TableRow><TableHead>{t('traecn.columnModels')}</TableHead><TableHead>{t('traecn.gatewayUSD')}</TableHead>
            <TableHead>{t('traecn.creditSamples')}</TableHead><TableHead>{t('traecn.usdPer100')}</TableHead><TableHead>{t('traecn.estimatedUSD')}</TableHead></TableRow></TableHeader>
          <TableBody>{rows.map(row => <TableRow key={row.model}>
            <TableCell><span className="flex items-center gap-1.5"><ModelLogo model={row.model} size={16} />{row.model}</span></TableCell>
            <TableCell className="tabular-nums">{traeCNUsageUSD(row.account_usd)}</TableCell>
            <TableCell className="tabular-nums">{row.samples > 0 ? <>{t('traecn.sampleCount', { count: row.samples })}<div className="whitespace-nowrap text-xs text-muted-foreground">{t('traecn.sampleAmounts', { credits: Number(row.sample_credits.toFixed(4)), usd: traeCNUsageUSD(row.sample_usd) })}</div></> : t('traecn.noCreditSample')}</TableCell>
            <TableCell className="tabular-nums">{row.usd_per_100_credits != null ? traeCNUsageUSD(row.usd_per_100_credits) : '—'}</TableCell>
            <TableCell className="tabular-nums">{valid && row.usd_per_100_credits != null ? traeCNUsageUSD(amount / 100 * row.usd_per_100_credits) : '—'}</TableCell>
          </TableRow>)}</TableBody>
        </Table>}
    </div>
  </Modal>
}
