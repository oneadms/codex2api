import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Loader2, Save, Trash2, Wand2 } from 'lucide-react'
import { api } from '@/api'
import PageHeader from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Select } from '@/components/ui/select'
import { cn } from '@/lib/utils'
import { getErrorMessage } from '@/utils/error'
import { useToast } from '@/hooks/useToast'
import type {
  APIKeyRow,
  PurgePolicy,
  PurgePolicyListResponse,
  PurgePolicyMode,
  PurgePolicyPreviewResponse,
  PurgePolicyWriteRequest,
} from '@/types'

const GLOBAL_KEY_ID = 0

const EMPTY_FORM: PurgePolicyWriteRequest = {
  enabled: false,
  mode: 'off',
  marker: '[gw-policy]',
  prefix: '',
  template: '',
}

function toForm(policy: PurgePolicy | null): PurgePolicyWriteRequest {
  if (!policy) return { ...EMPTY_FORM }
  return {
    enabled: policy.enabled,
    mode: policy.mode,
    marker: policy.marker || '[gw-policy]',
    prefix: policy.prefix ?? '',
    template: policy.template ?? '',
  }
}

export default function PromptInjection() {
  const { t } = useTranslation()
  const { showToast } = useToast()
  const [list, setList] = useState<PurgePolicyListResponse | null>(null)
  const [keys, setKeys] = useState<APIKeyRow[]>([])
  const [selected, setSelected] = useState<number>(GLOBAL_KEY_ID)
  const [draft, setDraft] = useState<{ keyId: number; form: PurgePolicyWriteRequest } | null>(null)
  const [preview, setPreview] = useState<PurgePolicyPreviewResponse | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const detailRequest = useRef(0)
  const form = draft?.keyId === selected ? draft.form : null
  const canEdit = form !== null && !busy

  const load = useCallback(async () => {
    const [policies, apiKeys] = await Promise.all([
      api.getPurgePolicies(),
      api.getAPIKeys({ view: 'lite' }),
    ])
    setList(policies)
    setKeys(apiKeys.keys ?? [])
  }, [])

  const loadPolicy = useCallback(async (apiKeyId: number) => {
    // 详情回来之前不能编辑；较旧的请求不能覆盖后选中的 Key。
    const request = ++detailRequest.current
    setDraft(null)
    setPreview(null)
    try {
      const detail = await api.getPurgePolicy(apiKeyId)
      if (request === detailRequest.current) setDraft({ keyId: apiKeyId, form: toForm(detail.policy) })
    } catch (err) {
      if (request === detailRequest.current) setError(getErrorMessage(err))
    }
  }, [])

  useEffect(() => {
    let stopped = false
    void load().catch(err => {
      if (!stopped) setError(getErrorMessage(err))
    })
    void loadPolicy(GLOBAL_KEY_ID)
    return () => {
      stopped = true
      detailRequest.current++
    }
  }, [load, loadPolicy])

  const refresh = () => {
    if (busy) return
    setError('')
    void load().catch(err => setError(getErrorMessage(err)))
    void loadPolicy(selected)
  }

  const onSelect = (value: string) => {
    if (busy) return
    const apiKeyId = Number(value)
    setSelected(apiKeyId)
    setError('')
    void loadPolicy(apiKeyId)
  }

  const updateForm = (change: Partial<PurgePolicyWriteRequest>) => {
    if (!canEdit) return
    setDraft(current => current?.keyId === selected ? { ...current, form: { ...current.form, ...change } } : current)
    setPreview(null)
  }

  const onPreview = () => {
    if (!form || busy) return
    setBusy(true)
    setError('')
    void api
      .previewPurgePolicy(form)
      .then(setPreview)
      .catch(err => setError(getErrorMessage(err)))
      .finally(() => setBusy(false))
  }

  const onSave = () => {
    if (!form || busy) return
    setBusy(true)
    setError('')
    void api
      .savePurgePolicy(selected, form)
      .then(({ policy }) => {
        setDraft({ keyId: selected, form: toForm(policy) })
        showToast(t('promptInjection.saved'), 'success')
        return load()
      })
      .catch(err => setError(getErrorMessage(err)))
      .finally(() => setBusy(false))
  }

  const onDelete = () => {
    if (!form || busy) return
    setBusy(true)
    setError('')
    void api
      .deletePurgePolicy(selected)
      .then(() => {
        showToast(t('promptInjection.deleted'), 'success')
        setDraft({ keyId: selected, form: toForm(null) })
        setPreview(null)
        return load()
      })
      .catch(err => setError(getErrorMessage(err)))
      .finally(() => setBusy(false))
  }

  const keyOptions = useMemo(
    () => [
      { label: t('promptInjection.globalOption'), value: String(GLOBAL_KEY_ID) },
      ...keys.map(key => ({ label: `#${key.id} ${key.name}`, value: String(key.id) })),
    ],
    [keys, t],
  )

  const modeOptions = useMemo(
    () => [
      { label: t('promptInjection.modeOff'), value: 'off' },
      { label: t('promptInjection.modeShadow'), value: 'shadow' },
      { label: t('promptInjection.modeEnforce'), value: 'enforce' },
    ],
    [t],
  )

  const bound = list?.policies.find(item => item.api_key_id === selected)

  return (
    <div className="space-y-5">
      <PageHeader
        title={t('promptInjection.title')}
        description={t('promptInjection.description')}
        onRefresh={refresh}
        actions={
          <Button disabled={!list || !canEdit} onClick={onSave}>
            <Save />
            {t('common.save')}
          </Button>
        }
      />

      {error && (
        <div role="alert" className="rounded-lg border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive">
          {error}
        </div>
      )}

      {!list ? (
        <div role="status" className="flex items-center gap-2 py-10 text-sm text-muted-foreground">
          <Loader2 className="size-4 animate-spin motion-reduce:animate-none" />
          {t('common.loading')}
        </div>
      ) : (
        <>
          <section className="rounded-xl border border-border bg-card p-4 sm:p-5">
            <div className="grid gap-4 md:grid-cols-3">
              <label className="space-y-1.5">
                <span className="text-xs font-medium text-muted-foreground">{t('promptInjection.boundKey')}</span>
                <Select value={String(selected)} onValueChange={onSelect} options={keyOptions} disabled={busy} />
              </label>
              <label className="space-y-1.5">
                <span className="text-xs font-medium text-muted-foreground">{t('promptInjection.mode')}</span>
                <Select
                  value={form?.mode ?? ''}
                  onValueChange={value => updateForm({ mode: value as PurgePolicyMode })}
                  options={modeOptions}
                  disabled={!canEdit}
                />
              </label>
              <label className="space-y-1.5">
                <span className="text-xs font-medium text-muted-foreground">{t('promptInjection.marker')}</span>
                <Input
                  value={form?.marker ?? ''}
                  onChange={event => updateForm({ marker: event.target.value })}
                  placeholder="[gw-policy]"
                  disabled={!canEdit}
                />
              </label>
            </div>

            <div className="mt-4 flex flex-wrap items-center gap-4">
              <label className="flex items-center gap-2 text-sm">
                <Switch
                  checked={form?.enabled ?? false}
                  onCheckedChange={checked => updateForm({ enabled: checked })}
                  disabled={!canEdit}
                />
                {t('promptInjection.enabled')}
              </label>
              <span className="text-xs text-muted-foreground">
                {!form
                  ? (error ? null : t('common.loading'))
                  : bound
                  ? t('promptInjection.boundMeta', {
                      version: bound.version,
                      bytes: bound.template_bytes,
                      updated: new Date(bound.updated_at).toLocaleString(),
                    })
                  : t('promptInjection.unboundMeta')}
              </span>
              <span className="ml-auto text-xs text-muted-foreground">
                {t('promptInjection.counts', { keys: list.key_count, global: list.has_global ? '1' : '0' })}
              </span>
            </div>
          </section>

          <section className="rounded-xl border border-border bg-card p-4 sm:p-5">
            <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
              <div>
                <h3 className="text-base font-semibold">{t('promptInjection.template')}</h3>
                <p className="mt-1 text-xs text-muted-foreground">{t('promptInjection.templateHint')}</p>
              </div>
              <div className="flex gap-2">
                <Button variant="outline" disabled={!canEdit} onClick={onPreview}>
                  <Wand2 />
                  {t('promptInjection.preview')}
                </Button>
                <Button variant="outline" disabled={!canEdit || !bound} onClick={onDelete}>
                  <Trash2 />
                  {t('promptInjection.remove')}
                </Button>
              </div>
            </div>
            <textarea
              aria-label={t('promptInjection.template')}
              className={cn(
                'min-h-[22rem] w-full rounded-lg border border-border bg-background p-3 font-mono text-xs leading-relaxed',
                'outline-none focus-visible:ring-2 focus-visible:ring-ring',
              )}
              value={form?.template ?? ''}
              onChange={event => updateForm({ template: event.target.value })}
              disabled={!canEdit}
              spellCheck={false}
            />
          </section>

          {preview && (
            <section className="rounded-xl border border-border bg-card p-4 sm:p-5">
              <div className="mb-3 flex items-center justify-between">
                <h3 className="text-base font-semibold">{t('promptInjection.previewTitle')}</h3>
                <span className="text-xs text-muted-foreground">
                  {t('promptInjection.previewBytes', { count: preview.bytes })}
                </span>
              </div>
              <pre className="max-h-96 overflow-auto whitespace-pre-wrap rounded-lg bg-muted/40 p-3 font-mono text-xs leading-relaxed">
                {preview.instruction}
              </pre>
            </section>
          )}

          <section className="rounded-xl border border-border bg-card p-4 sm:p-5">
            <h3 className="mb-3 text-base font-semibold">{t('promptInjection.listTitle')}</h3>
            {list.policies.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t('promptInjection.empty')}</p>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-sm">
                  <thead className="text-xs uppercase text-muted-foreground">
                    <tr>
                      <th className="py-2 pr-4">{t('promptInjection.colKey')}</th>
                      <th className="py-2 pr-4">{t('promptInjection.colMode')}</th>
                      <th className="py-2 pr-4">{t('promptInjection.colBytes')}</th>
                      <th className="py-2 pr-4">{t('promptInjection.colVersion')}</th>
                      <th className="py-2">{t('promptInjection.colUpdated')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {list.policies.map(item => (
                      <tr
                        key={item.api_key_id}
                        className={cn(
                          'border-t border-border/60',
                          !busy && 'cursor-pointer',
                          item.api_key_id === selected && 'bg-muted/40',
                        )}
                        onClick={() => onSelect(String(item.api_key_id))}
                      >
                        <td className="py-2 pr-4">
                          {item.api_key_id === GLOBAL_KEY_ID
                            ? t('promptInjection.globalOption')
                            : `#${item.api_key_id} ${item.api_key_name || ''}`}
                        </td>
                        <td className="py-2 pr-4">
                          <span
                            className={cn(
                              'inline-flex items-center rounded-md px-2 py-1 text-xs font-medium',
                              item.enabled && item.mode === 'enforce'
                                ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-400'
                                : 'bg-muted text-muted-foreground',
                            )}
                          >
                            {item.enabled ? item.mode : 'off'}
                          </span>
                        </td>
                        <td className="py-2 pr-4 tabular-nums">{item.template_bytes}</td>
                        <td className="py-2 pr-4 tabular-nums">{item.version}</td>
                        <td className="py-2 tabular-nums">{new Date(item.updated_at).toLocaleString()}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </>
      )}
    </div>
  )
}
