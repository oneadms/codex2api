import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import {
  ArrowDown,
  ArrowUpDown,
  ArrowUp,
  BarChart3,
  CheckCircle2,
  ChevronDown,
  CircleAlert,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  FileJson,
  FlaskConical,
  Fingerprint,
  KeyRound,
  Layers,
  CalendarCheck,
  ListRestart,
  Loader2,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  Upload,
  Power,
  PowerOff,
  Zap,
  X,
} from "lucide-react";
import { api, getAdminKey } from "../api";
import type {
  AccountGroup,
  AccountLiveStateResponse,
  AccountOperationSelector,
  AccountRow,
  AddOpenAIResponsesAccountRequest,
  AddTraeCNAccountsResponse,
  TraeCNCreditsPoolMode,
  TraeCNImportItem,
  TraeCNOAuthStatusResponse,
  UpdateOpenAIResponsesAccountRequest,
} from "../types";
import {
  parseTraeCNImportJSON,
  selectTraeCNImportEntries,
  traeCNImportPreviewLabel,
  type TraeCNImportPreviewItem,
} from "../lib/traecnImport";
import PageHeader from "../components/PageHeader";
import StateShell from "../components/StateShell";
import Pagination from "../components/Pagination";
import StatusBadge from "../components/StatusBadge";
import TraeCNCreditsCell from "../components/TraeCNCreditsCell";
import TraeCNModelUsageModal, { traeCNUsageUSD } from "../components/TraeCNModelUsage";
import AccountUsageModal from "../components/AccountUsageModal";
import OperationProgressToast from "../components/OperationProgressToast";
import OperationResultsModal from "../components/OperationResultsModal";
import { useTraeCNCredits } from "../hooks/useTraeCNCredits";
import { useTraeCNAccountUsage } from "../hooks/useTraeCNAccountUsage";
import { useOperationProgress } from "../hooks/useOperationProgress";
import { mergeAccountLiveState, useAccountLiveState } from "../hooks/useAccountLiveState";
import AccountGroupMultiSelect from "../components/AccountGroupMultiSelect";
import ModelLogo from "../components/ModelLogo";
import Modal from "../components/Modal";
import { CompactStat } from "../components/CompactStat";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { traeCNCreditsAvailability, traeCNCreditsBadgeKey } from "../lib/traecnCredits";
import { buildTraeCNModelSyncScope } from "../lib/traecnModelSync";
import { Badge } from "@/components/ui/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useToast } from "../hooks/useToast";
import { useConfirmDialog } from "../hooks/useConfirmDialog";
import { usePersistedPageSize, DEFAULT_PAGE_SIZE_OPTIONS } from "../hooks/usePersistedPageSize";
import { getErrorMessage } from "../utils/error";
import { formatBeijingTime, formatRelativeTime } from "../utils/time";
import { cn } from "@/lib/utils";

const DEFAULT_HOST = "https://trae-api-cn.mchost.guru";

// 兜底目录：只有接口没返回带目录时才用。逐字对齐 provider 的 config_name
// （大小写敏感，Trae 用它选后端），与后端 auth.TraeCNDefaultModelIDs 保持一致。
const DEFAULT_TRAE_MODELS = [
  "auto",
  "Doubao-Seed-Evolving",
  "Doubao-Seed-2.1-Pro",
  "Doubao-Seed-2.1-Turbo",
  "Doubao-Seed-Code",
  "Doubao_1_6",
  "doubao-for-auto",
  "glm-5.3-flash",
  "glm-5.3",
  "glm-5.2",
  "glm-5.1",
  "glm-5",
  "glm-4.7",
  "glm-4.7-auto",
  "glm-4.6",
  "DeepSeek-V4-Flash-Official",
  "DeepSeek-V4-Flash",
  "DeepSeek-V4-Pro-Official",
  "DeepSeek-V4-Pro",
  "kimi-k3",
  "kimi-k2.7-code",
  "kimi-k2",
  "minimax-m3",
  "minimax-m2.1",
  "minimax-m2",
  "qwen3.8-flash",
  "qwen3.8-max",
  "qwen-3.7-plus",
  "qwen-3.5",
  "qwen3-coder",
];

// copyText 复制文本到剪贴板；失败抛错由调用方提示。
async function copyText(value: string): Promise<void> {
  if (!value) return;
  await navigator.clipboard.writeText(value);
}

// shortDeviceCode 设备码较长，列表里只展示可辨识的前后片段。
function shortDeviceCode(value?: string): string {
  const code = (value ?? "").trim();
  if (!code) return "—";
  if (code.length <= 12) return code;
  return `${code.slice(0, 6)}…${code.slice(-4)}`;
}

// downloadBlob 触发浏览器下载（与 Codex/Grok 账号页同款实现）。
function downloadBlob(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

// 状态徽章旁的调度中标签：正在处理请求（active/occupied > 0）时出现，
// 与 Codex 账号页的 AccountConcurrencyBadge 同款式——蓝色脉冲点 + 调度中 + 并发数，
// 开启会话槽缓冲时显示 真实在途/占用槽位。
function TraeCNConcurrencyBadge({ account }: { account: AccountRow }) {
  const { t } = useTranslation();
  const active = Math.max(0, account.active_requests ?? 0);
  const occupied = Math.max(active, account.occupied_requests ?? active);
  if (occupied === 0) return null;
  const buffered = occupied - active;
  const showOccupied = account.session_slot_buffer_enabled === true;
  return (
    <span
      className="inline-flex items-center gap-1 rounded-md bg-blue-50 px-1.5 py-0.5 text-[11px] font-medium tabular-nums text-blue-600 ring-1 ring-inset ring-blue-500/20 dark:bg-blue-950 dark:text-blue-400 dark:ring-blue-400/20"
      title={showOccupied
        ? `${t("traecn.schedulingBadge")} · ${t("accounts.occupiedRequestsTooltip", { active, occupied, buffered })}`
        : `${t("traecn.schedulingBadge")} · ${t("accounts.activeRequestsTooltip", { count: active })}`}
    >
      <span className="size-1.5 animate-pulse rounded-full bg-blue-500 dark:bg-blue-400" aria-hidden />
      {t("traecn.schedulingBadge")}
      <span className="font-semibold">{showOccupied ? `${active}/${occupied}` : active}</span>
    </span>
  );
}

function TraeCNSchedulerPriorityBadge({ account }: { account: AccountRow }) {
  const { t } = useTranslation();
  const raw = account.scheduler_priority;
  const priority = typeof raw === "number" && Number.isFinite(raw) ? Math.trunc(raw) : 0;
  const value = priority > 0 ? `+${priority}` : String(priority);
  const tone =
    priority > 0
      ? "border-blue-500/25 bg-blue-500/10 text-blue-700 dark:text-blue-300"
      : priority < 0
        ? "border-amber-500/25 bg-amber-500/10 text-amber-700 dark:text-amber-300"
        : "border-border bg-muted/40 text-muted-foreground";

  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-md border px-1.5 py-0.5 text-[10px] font-semibold tabular-nums ${tone}`}
      title={t("accounts.schedulerPriorityBadgeTitle", { value })}
    >
      P {value}
    </span>
  );
}

// 状态筛选与 Codex/Claude 对齐：normal=正常可调度（scheduling 同义），
// rate_limited=限流（TraeCN 的积分耗尽/429 冷却都会落到这里），
// disabled/error 保持原语义。旧值 active 仍接受，等价于 scheduling。
type StatusFilter = "all" | "normal" | "scheduling" | "rate_limited" | "disabled" | "error";
const TRAECN_STATUS_FILTER_ALIASES: Record<string, Exclude<StatusFilter, "all">> = {
  active: "scheduling",
};
type SortKey = "priority" | "importTime" | "updatedAt";
const SORT_FIELD: Record<SortKey, "scheduler_priority" | "created_at" | "updated_at"> = {
  priority: "scheduler_priority",
  importTime: "created_at",
  updatedAt: "updated_at",
};

const MIN_SCHEDULER_PRIORITY = -99999;
const MAX_SCHEDULER_PRIORITY = 99999;

function formatSchedulerPriorityInput(value?: number | null): string {
  if (typeof value !== "number" || value === 0) return "";
  return String(Math.trunc(value));
}

function parseSchedulerPriorityInput(value: string): { valid: boolean; value: number | null } {
  const trimmed = value.trim();
  if (!trimmed) return { valid: true, value: null };
  if (!/^-?\d+$/.test(trimmed)) return { valid: false, value: null };
  const parsed = Number.parseInt(trimmed, 10);
  if (!Number.isFinite(parsed) || parsed < MIN_SCHEDULER_PRIORITY || parsed > MAX_SCHEDULER_PRIORITY) {
    return { valid: false, value: null };
  }
  return { valid: true, value: parsed === 0 ? null : parsed };
}

function SchedulerPriorityField({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  const { t } = useTranslation();
  const invalid = value.trim() !== "" && !parseSchedulerPriorityInput(value).valid;
  return (
    <label className="block space-y-1.5">
      <span className="text-xs font-semibold text-muted-foreground">{t("accounts.schedulerPriorityLabel")}</span>
      <Input
        inputMode="numeric"
        value={value}
        onChange={(event) => onChange(event.target.value)}
        placeholder={t("accounts.schedulerPriorityPlaceholder")}
      />
      <span className={`block text-[11px] ${invalid ? "text-destructive" : "text-muted-foreground"}`}>
        {invalid ? t("accounts.schedulerPriorityRange") : t("accounts.schedulerPriorityDefault")}
      </span>
    </label>
  );
}

function parseLines(value: string): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const raw of value.split(/[\n,\r\t]+/)) {
    const item = raw.trim();
    if (!item || seen.has(item.toLowerCase())) continue;
    seen.add(item.toLowerCase());
    result.push(item);
  }
  return result;
}

function accountLabel(account: AccountRow): string {
  return account.name?.trim() || account.email?.trim() || account.traecn_host?.trim() || `ID ${account.id}`;
}

function ImportResult({ result }: { result: AddTraeCNAccountsResponse }) {
  const { t } = useTranslation();
  return (
    <div className="space-y-2 rounded-lg border border-border bg-muted/25 p-3">
      <div className="flex flex-wrap items-center gap-2 text-sm font-semibold">
        <CheckCircle2 className="size-4 text-emerald-600" />
        {t("traecn.importSummary", { success: result.success, failed: result.failed })}
      </div>
      <div className="max-h-44 space-y-1 overflow-y-auto pr-1">
        {result.items.map((item: TraeCNImportItem) => (
          <div key={`${item.index}-${item.id ?? "error"}`} className="flex items-start gap-2 text-xs">
            {item.stored ? (
              <CheckCircle2 className="mt-0.5 size-3.5 shrink-0 text-emerald-600" />
            ) : (
              <CircleAlert className="mt-0.5 size-3.5 shrink-0 text-destructive" />
            )}
            <span className="min-w-0 break-all text-muted-foreground">
              #{item.index} {item.name || ""}
              {item.user_id ? ` · ${item.user_id}` : ""}
              {item.error ? ` · ${item.error}` : ""}
              {item.warning ? ` · ${item.warning}` : ""}
            </span>
          </div>
        ))}
      </div>
    </div>
  );
}

interface TraeCNTestEvent {
  type: "test_start" | "content" | "test_complete" | "error";
  text?: string;
  model?: string;
  success?: boolean;
  error?: string;
}

function TraeCNTestConnectionModal({
  account,
  availableModels,
  preferredModel,
  onClose,
  onSettled,
}: {
  account: AccountRow;
  availableModels: string[];
  preferredModel?: string;
  onClose: () => void;
  onSettled: () => void;
}) {
  const { t } = useTranslation();
  const [output, setOutput] = useState<string[]>([]);
  const [status, setStatus] = useState<"idle" | "connecting" | "streaming" | "success" | "error">("idle");
  const [model, setModel] = useState("");
  const testModels = useMemo(() => {
    const seen = new Set<string>();
    const result: string[] = [];
    for (const raw of availableModels.length ? availableModels : DEFAULT_TRAE_MODELS) {
      const value = raw.trim();
      const key = value.toLowerCase();
      if (!value || key.includes("image") || seen.has(key)) continue;
      seen.add(key);
      result.push(value);
    }
    return result;
  }, [availableModels]);
  const [selectedModel, setSelectedModel] = useState("");
  const [errorMessage, setErrorMessage] = useState("");
  const abortRef = useRef<AbortController | null>(null);
  const outputEndRef = useRef<HTMLDivElement>(null);
  const settledRef = useRef(false);
  const onSettledRef = useRef(onSettled);
  onSettledRef.current = onSettled;

  const markSettled = useCallback(() => {
    if (settledRef.current) return;
    settledRef.current = true;
    onSettledRef.current();
  }, []);

  useEffect(() => {
    const isSelectedModelAvailable = testModels.some((candidate) => candidate.toLowerCase() === selectedModel.toLowerCase());
    if (isSelectedModelAvailable) return;
    const preferred = preferredModel?.trim();
    const preferredModelInCatalog = preferred && testModels.find((candidate) => candidate.toLowerCase() === preferred.toLowerCase());
    setSelectedModel(preferredModelInCatalog || testModels[0] || "auto");
  }, [preferredModel, selectedModel, testModels]);

  const runTest = useCallback(async () => {
    if (!selectedModel || status === "connecting" || status === "streaming") return;
    const controller = new AbortController();
    abortRef.current = controller;
    settledRef.current = false;
    setOutput([]);
    setModel(selectedModel);
    setErrorMessage("");
    setStatus("connecting");

    try {
      const adminKey = getAdminKey();
      const query = new URLSearchParams({ model: selectedModel });
      const response = await fetch(`/api/admin/accounts/${account.id}/test?${query.toString()}`, {
        signal: controller.signal,
        headers: adminKey ? { "X-Admin-Key": adminKey } : undefined,
      });

      if (!response.ok) {
        const body = await response.text();
        let message = `HTTP ${response.status}`;
        try {
          const parsed = JSON.parse(body) as { error?: string };
          if (parsed.error) message = parsed.error;
        } catch {
          if (body.trim()) message = body.trim();
        }
        setStatus("error");
        setErrorMessage(message);
        markSettled();
        return;
      }

      const reader = response.body?.getReader();
      if (!reader) {
        setStatus("error");
        setErrorMessage(t("accounts.browserStreamingUnsupported"));
        markSettled();
        return;
      }

      const decoder = new TextDecoder();
      let buffer = "";
      let receivedTerminalEvent = false;

      const processLines = (lines: string[]) => {
        for (const line of lines) {
          const trimmed = line.trim();
          if (!trimmed.startsWith("data: ")) continue;
          try {
            const event = JSON.parse(trimmed.slice(6)) as TraeCNTestEvent;
            switch (event.type) {
              case "test_start":
                setModel(event.model || selectedModel);
                setStatus("streaming");
                break;
              case "content":
                if (event.text) setOutput((previous) => [...previous, event.text!]);
                break;
              case "test_complete":
                receivedTerminalEvent = true;
                setStatus(event.success ? "success" : "error");
                break;
              case "error":
                receivedTerminalEvent = true;
                setStatus("error");
                setErrorMessage(event.error || t("accounts.unknownError"));
                break;
            }
          } catch {
            // Ignore incomplete or non-JSON SSE lines.
          }
        }
      };

      while (true) {
        const { done, value } = await reader.read();
        if (done) {
          buffer += decoder.decode();
          break;
        }
        buffer += decoder.decode(value, { stream: true });
        const lines = buffer.split("\n");
        buffer = lines.pop() || "";
        processLines(lines);
      }
      if (buffer.trim()) processLines([buffer]);

      if (receivedTerminalEvent) {
        markSettled();
      } else {
        setStatus("error");
        setErrorMessage(t("accounts.connectionEndedUnexpectedly"));
        markSettled();
      }
    } catch (error: unknown) {
      if (error instanceof DOMException && error.name === "AbortError") return;
      setStatus("error");
      setErrorMessage(error instanceof Error ? error.message : t("accounts.connectionFailed"));
      markSettled();
    }
  }, [account.id, markSettled, selectedModel, status, t]);

  useEffect(() => () => {
    abortRef.current?.abort();
  }, []);

  useEffect(() => {
    outputEndRef.current?.scrollIntoView({ behavior: "smooth" });
  }, [output]);

  const statusText = {
    idle: t("traecn.selectTestModel"),
    connecting: t("accounts.connecting"),
    streaming: t("accounts.receivingResponse"),
    success: t("accounts.testSuccess"),
    error: t("accounts.testFailed"),
  }[status];
  const StatusIcon = status === "success" ? CheckCircle2 : status === "error" ? CircleAlert : Loader2;
  const statusColor = status === "success" ? "text-emerald-600" : status === "error" ? "text-destructive" : "text-muted-foreground";

  return (
    <Modal
      show
      title={t("accounts.testConnectionTitle", { account: accountLabel(account) })}
      onClose={() => {
        abortRef.current?.abort();
        onClose();
      }}
      footer={
        <div className="flex w-full items-center justify-end gap-2">
          <Button
            variant="outline"
            onClick={() => {
              abortRef.current?.abort();
              onClose();
            }}
          >
            {t("common.close")}
          </Button>
          <Button onClick={() => void runTest()} disabled={!selectedModel || status === "connecting" || status === "streaming"}>
            {status === "connecting" || status === "streaming" ? <Loader2 className="size-4 animate-spin" /> : <Zap className="size-4" />}
            {status === "connecting" || status === "streaming" ? t("accounts.testing") : t("traecn.startTest")}
          </Button>
        </div>
      }
      contentClassName="sm:max-w-[680px]"
    >
      <div className="space-y-4">
        <label className="block space-y-1.5">
          <span className="text-xs font-semibold text-muted-foreground">{t("traecn.selectTestModel")}</span>
          <Select
            value={selectedModel}
            onValueChange={setSelectedModel}
            options={testModels.map((value) => ({ label: value, value }))}
            disabled={status === "connecting" || status === "streaming"}
          />
        </label>

        <div className={`flex items-center gap-1.5 text-sm font-semibold ${statusColor}`}>
          <StatusIcon className={cn("size-4", (status === "connecting" || status === "streaming") && "animate-spin")} />
          <span>{statusText}</span>
          {model ? <span className="font-mono text-xs font-normal text-muted-foreground">· {model}</span> : null}
        </div>

        {(output.length > 0 || status === "connecting" || status === "streaming") && (
          <div className="min-h-[80px] max-h-[240px] overflow-auto whitespace-pre-wrap break-all rounded-lg border border-border bg-muted/30 p-3 text-[13px] leading-relaxed" style={{ fontFamily: "var(--font-geist-mono)" }}>
            {output.length === 0 && status === "connecting" ? <span className="animate-pulse text-muted-foreground">{t("accounts.sendingTestRequest")}</span> : null}
            {output.join("")}
            <div ref={outputEndRef} />
          </div>
        )}

        {errorMessage ? (
          <div className="rounded-xl border border-red-200 bg-red-50 p-3.5 text-red-600 dark:border-red-900/50 dark:bg-red-950/30 dark:text-red-400">
            <div className="mb-2 text-sm font-semibold">{t("accounts.failureDetails")}</div>
            <pre className="max-h-[34vh] overflow-auto whitespace-pre-wrap break-all text-[13px] leading-relaxed" style={{ fontFamily: "var(--font-geist-mono)" }}>{errorMessage}</pre>
          </div>
        ) : null}

        {status === "success" ? (
          <div className="flex items-center gap-2 rounded-xl border border-emerald-200 bg-emerald-50 px-4 py-2.5 text-sm text-emerald-700 dark:border-emerald-900/50 dark:bg-emerald-950/30 dark:text-emerald-400">
            <CheckCircle2 className="size-4 shrink-0" />
            {t("accounts.testAutoReset")}
          </div>
        ) : null}
      </div>
    </Modal>
  );
}

function GroupChips({ account, groups }: { account: AccountRow; groups: AccountGroup[] }) {
  const selected = (account.group_ids ?? [])
    .map((id) => groups.find((group) => group.id === id))
    .filter((group): group is AccountGroup => Boolean(group));
  if (selected.length === 0) return <span className="text-xs text-muted-foreground">-</span>;
  return (
    <div className="flex max-w-52 flex-wrap gap-1">
      {selected.slice(0, 3).map((group) => (
        <span
          key={group.id}
          className="inline-flex max-w-36 items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-semibold"
          style={{ color: group.color || "#2563eb", backgroundColor: `${group.color || "#2563eb"}14` }}
          title={group.description || group.name}
        >
          <span className="size-1.5 shrink-0 rounded-full bg-current" />
          <span className="truncate">{group.name}</span>
        </span>
      ))}
      {selected.length > 3 ? <span className="text-[10px] text-muted-foreground">+{selected.length - 3}</span> : null}
    </div>
  );
}

// 模型列：Trae CN 账号的模型目录动辄几十个（截图里是 44 个），单元格里只放前几个
// 可读的，剩下的通过「全部 N」打开完整列表——以前只有一个 "+41" 的纯文本，压根看不出
// 到底有哪些模型。
const MODEL_CELL_LIMIT = 3;

function ModelCatalogChip({ model, tone = "solid" }: { model: string; tone?: "solid" | "muted" }) {
  return (
    <span
      title={model}
      className={cn(
        "inline-flex max-w-[11rem] items-center truncate rounded-md border px-1.5 py-0.5 font-mono text-[10px] leading-4",
        tone === "solid"
          ? "border-border/70 bg-muted/60 text-foreground/85"
          : "border-dashed border-border/70 bg-transparent text-muted-foreground",
      )}
    >
      {model}
    </span>
  );
}

function TraeCNModelsCell({
  account,
  catalog,
  onOpen,
}: {
  account: AccountRow;
  catalog: string[];
  onOpen: () => void;
}) {
  const { t } = useTranslation();
  const own = (account.models ?? []).filter(Boolean);
  const inherited = own.length === 0;
  const resolved = inherited ? catalog.filter(Boolean) : own;
  if (resolved.length === 0) {
    return <span className="text-xs text-muted-foreground">{t("common.noData")}</span>;
  }
  return (
    <div className="flex max-w-[19rem] flex-col gap-1">
      <div className="flex flex-wrap items-center gap-1">
        {inherited ? (
          <span
            title={t("traecn.modelsInheritedHint")}
            className="inline-flex items-center gap-1 rounded-md bg-primary/10 px-1.5 py-0.5 text-[10px] font-semibold text-primary"
          >
            <Layers className="size-3" />
            {t("traecn.modelsInherited")}
          </span>
        ) : null}
        {resolved.slice(0, MODEL_CELL_LIMIT).map((model) => (
          <ModelCatalogChip key={model} model={model} tone={inherited ? "muted" : "solid"} />
        ))}
      </div>
      <button
        type="button"
        onClick={onOpen}
        title={t("traecn.modelsViewAllHint")}
        className="group inline-flex w-fit items-center gap-1 rounded-md border border-border/70 bg-background px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground transition-colors hover:border-primary/40 hover:bg-primary/5 hover:text-primary"
      >
        {resolved.length > MODEL_CELL_LIMIT
          ? t("traecn.modelsViewAll", { count: resolved.length })
          : t("traecn.modelsViewList")}
        <ChevronDown className="size-3 transition-transform group-hover:translate-y-px" />
      </button>
    </div>
  );
}

function TraeCNModelsModal({
  account,
  catalog,
  onClose,
}: {
  account: AccountRow | null;
  catalog: string[];
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { showToast } = useToast();
  const [query, setQuery] = useState("");
  useEffect(() => setQuery(""), [account?.id]);
  const own = (account?.models ?? []).filter(Boolean);
  const inherited = own.length === 0;
  const resolved = useMemo(() => {
    const source = inherited ? catalog : own;
    const unique = Array.from(new Set(source.filter(Boolean)));
    return inherited ? unique : unique.sort((a, b) => a.localeCompare(b));
  }, [catalog, own, inherited]);
  const keyword = query.trim().toLowerCase();
  const filtered = useMemo(
    () => (keyword ? resolved.filter((model) => model.toLowerCase().includes(keyword)) : resolved),
    [keyword, resolved],
  );
  if (!account) return null;
  const copy = async (value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      showToast(t("common.copied"), "success");
    } catch {
      showToast(t("common.copyFailed"), "error");
    }
  };
  return (
    <Modal
      show
      title={
        <span className="flex items-center gap-2">
          {t("traecn.modelsModalTitle")}
          <Badge variant="secondary" className="font-mono text-[10px]">{resolved.length}</Badge>
        </span>
      }
      onClose={onClose}
      contentClassName="sm:max-w-[720px]"
      footer={
        <>
          <Button variant="outline" onClick={onClose}>{t("common.close")}</Button>
          <Button onClick={() => void copy(resolved.join("\n"))} disabled={resolved.length === 0}>
            <Copy className="size-4" />
            {t("traecn.modelsCopyAll")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          <span className="truncate font-semibold text-foreground">{accountLabel(account)}</span>
          <span
            className={cn(
              "inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-semibold",
              inherited ? "bg-primary/10 text-primary" : "bg-muted text-foreground/80",
            )}
          >
            {inherited ? <Layers className="size-3" /> : null}
            {inherited ? t("traecn.modelsInherited") : t("traecn.modelsOwn")}
          </span>
          <span className="ml-auto font-mono text-[11px]">
            {t("traecn.modelsShowing", { shown: filtered.length, total: resolved.length })}
          </span>
        </div>
        <div className="relative">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            autoFocus
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={t("traecn.modelsSearchPlaceholder")}
            className="pl-8"
          />
        </div>
        {filtered.length === 0 ? (
          <div className="rounded-lg border border-dashed border-border px-3 py-6 text-center text-xs text-muted-foreground">
            {t("traecn.modelsNoMatch")}
          </div>
        ) : (
          <div className="flex max-h-[46vh] flex-wrap gap-1.5 overflow-y-auto rounded-lg border border-border/70 bg-muted/20 p-2">
            {filtered.map((model) => (
              <button
                key={model}
                type="button"
                onClick={() => void copy(model)}
                title={t("traecn.modelsCopyOne", { model })}
                className="group inline-flex max-w-full items-center gap-1 rounded-md border border-border/70 bg-background px-2 py-1 font-mono text-[11px] text-foreground/85 transition-colors hover:border-primary/40 hover:bg-primary/5 hover:text-primary"
              >
                <ModelLogo model={model} size={16} className="shrink-0" />
                <span className="truncate">{model}</span>
                <Copy className="size-3 shrink-0 opacity-0 transition-opacity group-hover:opacity-60" />
              </button>
            ))}
          </div>
        )}
      </div>
    </Modal>
  );
}

function AccountActions({
  account,
  busy,
  onTest,
  onRefresh,
  onSyncModels,
  onCheckin,
  onEdit,
  onToggle,
  onDelete,
}: {
  account: AccountRow;
  busy: string | null;
  onTest: () => void;
  onRefresh: () => void;
  onSyncModels: () => void;
  onCheckin: () => void;
  onEdit: () => void;
  onToggle: () => void;
  onDelete: () => void;
}) {
  const { t } = useTranslation();
  const isBusy = Boolean(busy);
  // Responses 上游没有 Trae 的令牌、签到与模型目录，隐藏这些操作避免打出必然失败的请求。
  const isResponsesUpstream = account.openai_responses_api === true;
  return (
    <div className="flex items-center justify-end gap-1">
      <Button variant="ghost" size="icon-xs" title={t("accounts.testConnection")} aria-label={t("accounts.testConnection")} disabled={isBusy} onClick={onTest}>
        <Zap className={cn("size-3.5", busy === "test" && "animate-pulse")} />
      </Button>
      {isResponsesUpstream ? null : (
        <>
          <Button variant="ghost" size="icon-xs" title={t("traecn.refreshAccount")} disabled={isBusy} onClick={onRefresh}>
            <RefreshCw className={cn("size-3.5", busy === "refresh" && "animate-spin")} />
          </Button>
          <Button variant="ghost" size="icon-xs" title={t("traecn.checkin")} aria-label={t("traecn.checkin")} disabled={isBusy} onClick={onCheckin}>
            <CalendarCheck className={cn("size-3.5", busy === "checkin" && "animate-pulse")} />
          </Button>
          <Button variant="ghost" size="icon-xs" title={t("traecn.syncModels")} aria-label={t("traecn.syncModels")} disabled={isBusy} onClick={onSyncModels}>
            <ListRestart className={cn("size-3.5", busy === "syncModels" && "animate-spin")} />
          </Button>
        </>
      )}
      <Button variant="ghost" size="icon-xs" title={t("traecn.editAccount")} disabled={isBusy} onClick={onEdit}>
        <Edit3 className="size-3.5" />
      </Button>
      <Button variant="ghost" size="icon-xs" title={account.enabled === false ? t("traecn.enableAccount") : t("traecn.disableAccount")} disabled={isBusy} onClick={onToggle}>
        {account.enabled === false ? <Power className="size-3.5" /> : <PowerOff className="size-3.5" />}
      </Button>
      <Button variant="ghost" size="icon-xs" title={t("traecn.deleteAccount")} disabled={isBusy} onClick={onDelete}>
        <Trash2 className="size-3.5 text-destructive" />
      </Button>
    </div>
  );
}

export default function TraeCNAccounts({ headerSlot }: { headerSlot?: ReactNode } = {}) {
  const { t } = useTranslation();
  const { showToast } = useToast();
  const { confirm, confirmDialog } = useConfirmDialog();
  const {
    operationProgress,
    operationResults,
    runStreamingOperation,
    closeOperationProgress,
    closeOperationResults,
  } = useOperationProgress(true);
  const requestAbortRef = useRef<AbortController | null>(null);
  const [accounts, setAccounts] = useState<AccountRow[]>([]);
  // 积分与模型用量接口只服务原生 Trae 账号，Responses 上游不参与查询。
  const creditAccountIDs = useMemo(() => accounts.filter(account => !account.openai_responses_api).map(account => account.id), [accounts]);
  const { states: creditStates, refresh: refreshCredits } = useTraeCNCredits(creditAccountIDs);
  const [groups, setGroups] = useState<AccountGroup[]>([]);
  const traeGroups = useMemo(() => groups.filter((group) => group.channel === "traecn"), [groups]);
  const [models, setModels] = useState<string[]>(DEFAULT_TRAE_MODELS);
  const [traecnTestModel, setTraeCNTestModel] = useState("auto");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [total, setTotal] = useState(0);
  const [summary, setSummary] = useState<{
    total: number;
    normal: number;
    active: number;
    rateLimited: number;
    disabled: number;
    error: number;
  } | null>(null);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = usePersistedPageSize("traecn-accounts", 20, DEFAULT_PAGE_SIZE_OPTIONS);
  const [search, setSearch] = useState("");
  const [debouncedSearch, setDebouncedSearch] = useState("");
  const [status, setStatus] = useState<StatusFilter>("all");
  const [sortKey, setSortKey] = useState<SortKey>("importTime");
  const [sortDir, setSortDir] = useState<"asc" | "desc">("desc");
  const [busy, setBusy] = useState<{ id: number; action: string } | null>(null);
  const [testingAccount, setTestingAccount] = useState<AccountRow | null>(null);
  const [modelsAccount, setModelsAccount] = useState<AccountRow | null>(null);
  const [usageAccount, setUsageAccount] = useState<AccountRow | null>(null);
  const [showConversion, setShowConversion] = useState(false);
  const [usageRevision, setUsageRevision] = useState(0);
  const { accountUsage, usageError } = useTraeCNAccountUsage(creditAccountIDs, usageRevision);
  const [showAdd, setShowAdd] = useState(false);
  const [showResponsesAdd, setShowResponsesAdd] = useState(false);
  const [responsesForm, setResponsesForm] = useState<AddOpenAIResponsesAccountRequest>({
    base_url: "https://api.openai.com",
    api_key: "",
    models: [],
    proxy_url: "",
    group_ids: [],
  });
  const [responsesModelDraft, setResponsesModelDraft] = useState("");
  const [responsesSchedulerPriorityInput, setResponsesSchedulerPriorityInput] = useState("");
  const [responsesModelsLoading, setResponsesModelsLoading] = useState(false);
  const [responsesAdding, setResponsesAdding] = useState(false);
  const [responsesEditForm, setResponsesEditForm] = useState<UpdateOpenAIResponsesAccountRequest>({
    name: "",
    base_url: "https://api.openai.com",
    api_key: "",
    balance_query_url: "",
    models: [],
    group_ids: [],
    model_mapping: "",
    codex_client_metadata_mode: "auto",
    codex_passthrough_mode: "off",
    responses_upstream_transport: "http",
    proxy_url: "",
    custom_headers: null,
    scheduler_priority: null,
  });
  const [responsesEditModelDraft, setResponsesEditModelDraft] = useState("");
  const [responsesEditPriorityInput, setResponsesEditPriorityInput] = useState("");
  const [responsesEditModelsLoading, setResponsesEditModelsLoading] = useState(false);
  const [addMethod, setAddMethod] = useState<"oauth" | "rt" | "json">("oauth");
  const [addForm, setAddForm] = useState({ name: "", refreshTokens: "", host: DEFAULT_HOST, proxyURL: "", groupIDs: [] as number[], enabled: true, schedulerPriority: "" });
  const [addResult, setAddResult] = useState<AddTraeCNAccountsResponse | null>(null);
  const [adding, setAdding] = useState(false);
  const [exporting, setExporting] = useState(false);
  // 勾选的账号：导出可以只导选中的那几个（导出接口支持 ids）。
  const [selectedIDs, setSelectedIDs] = useState<Set<number>>(new Set());
  // 独立的 JSON 导入弹窗（工具栏入口）；添加弹窗的 JSON 页签共用同一份状态。
  const [showJSONImport, setShowJSONImport] = useState(false);
  const [importing, setImporting] = useState(false);
  const [batchDeleting, setBatchDeleting] = useState(false);
  const [batchTesting, setBatchTesting] = useState(false);
  const [batchCheckingIn, setBatchCheckingIn] = useState(false);
  const [batchSyncingModels, setBatchSyncingModels] = useState(false);
  const batchOperationRef = useRef(false);
  const batchActionsBusy = batchTesting || batchCheckingIn || batchSyncingModels || batchDeleting;
  const [jsonPreview, setJsonPreview] = useState<{ items: TraeCNImportPreviewItem[]; error?: string }>({ items: [] });
  const [jsonSelected, setJsonSelected] = useState<Set<number>>(new Set());
  // OAuth 授权会话：从 start 拿到授权链接，轮询到 ready 后自动建号。
  const [oauthSession, setOauthSession] = useState<TraeCNOAuthStatusResponse | null>(null);
  const [oauthBusy, setOauthBusy] = useState(false);
  const [oauthClaiming, setOauthClaiming] = useState(false);
  const [oauthCallbackInput, setOauthCallbackInput] = useState("");
  const oauthPollRef = useRef<AbortController | null>(null);
  const oauthClaimingRef = useRef(false);
  // 轮询回调里读到的必须是最新的表单值（名称/代理/分组）。
  const addFormRef = useRef(addForm);
  addFormRef.current = addForm;
  const [jsonText, setJsonText] = useState("");
  const jsonFileRef = useRef<HTMLInputElement | null>(null);
  const [editing, setEditing] = useState<AccountRow | null>(null);
  const [editForm, setEditForm] = useState({ name: "", host: DEFAULT_HOST, proxyURL: "", groupIDs: [] as number[], creditsPool: "auto" as TraeCNCreditsPoolMode, schedulerPriority: "" });
  const [saving, setSaving] = useState(false);

  const reloadGroups = useCallback(async () => {
    try {
      const response = await api.listAccountGroups();
      setGroups(response.groups ?? []);
    } catch {
      // Group filtering is optional; account loading should remain usable.
    }
  }, []);

  const reload = useCallback(async (silent = false) => {
    requestAbortRef.current?.abort();
    const controller = new AbortController();
    requestAbortRef.current = controller;
    if (!silent) setLoading(true);
    try {
      const response = await api.getAccountsPage({
        channel: "traecn",
        page,
        pageSize,
        search: debouncedSearch,
        status,
        sort: SORT_FIELD[sortKey],
        order: sortDir,
      }, controller.signal);
      if (controller.signal.aborted) return;
      setAccounts((response.accounts ?? []).filter((account) => account.traecn_api !== false));
      setUsageRevision(n => n + 1);
      setTotal(response.total ?? 0);
      setSummary({
        total: response.summary?.total ?? response.total ?? 0,
        normal: response.summary?.normal ?? 0,
        active: response.summary?.active ?? 0,
        rateLimited: response.summary?.rate_limited ?? 0,
        disabled: response.summary?.disabled ?? 0,
        error: response.summary?.error ?? 0,
      });
      if (response.page !== page) setPage(response.page);
      setError(null);
    } catch (loadError) {
      if (controller.signal.aborted) return;
      const message = getErrorMessage(loadError);
      setError(message);
      showToast(message, "error");
    } finally {
      if (requestAbortRef.current === controller) setLoading(false);
    }
  }, [debouncedSearch, page, pageSize, showToast, sortDir, sortKey, status]);

  // 当前页的实时在途并发是易变状态，单独轻量轮询（/accounts/live 只读内存原子计数），
  // 与 Codex/Grok/Claude 账号页一致：并发徽章和调度中标签每秒刷新，
  // 不触发整页账号快照重建。
  const visibleAccountIDs = useMemo(() => accounts.map((account) => account.id), [accounts]);
  const usageButton = (account: AccountRow) => (
    <Button variant="link" size="sm" className="h-auto gap-1.5 p-0 tabular-nums" onClick={() => setUsageAccount(account)}
      title={usageError || t("traecn.gatewayUSDHint")} aria-label={`${t("accounts.usageDetail")} · ${accountLabel(account)}`}>
      <BarChart3 className="size-3.5" />{accountUsage[account.id] ? traeCNUsageUSD(accountUsage[account.id].account_usd) : usageError ? t("traecn.usageUnavailable") : "—"}
    </Button>
  );
  const applyAccountLiveState = useCallback((response: AccountLiveStateResponse) => {
    setAccounts((current) => mergeAccountLiveState(current, response));
  }, []);
  useAccountLiveState(visibleAccountIDs, applyAccountLiveState);

  useEffect(() => { void reloadGroups(); }, [reloadGroups]);
  useEffect(() => { void reload(); }, [reload]);
  useEffect(() => () => requestAbortRef.current?.abort(), []);
  useEffect(() => () => oauthPollRef.current?.abort(), []);
  useEffect(() => {
    const timer = window.setTimeout(() => { setDebouncedSearch(search.trim()); setPage(1); }, 250);
    return () => window.clearTimeout(timer);
  }, [search]);
  useEffect(() => { setPage(1); }, [status]);
  const reloadModels = useCallback(async () => {
    const response = await api.getModels();
    setModels(response.traecn_models?.length ? response.traecn_models : DEFAULT_TRAE_MODELS);
  }, []);
  useEffect(() => { void reloadModels().catch(() => undefined); }, [reloadModels]);
  useEffect(() => {
    void api.getSettings().then((response) => {
      const configuredModel = response.traecn_test_model?.trim();
      if (configuredModel) setTraeCNTestModel(configuredModel);
    }).catch(() => undefined);
  }, []);

  const openAdd = () => {
    setAddResult(null);
    setAddForm({ name: "", refreshTokens: "", host: DEFAULT_HOST, proxyURL: "", groupIDs: [], enabled: true, schedulerPriority: "" });
    setJsonText("");
    resetOAuthSession();
    setAddMethod("oauth");
    setShowAdd(true);
  };

  const openResponsesAdd = () => {
    setResponsesForm({
      base_url: "https://api.openai.com",
      api_key: "",
      models: [],
      proxy_url: "",
      group_ids: traeGroups[0] ? [traeGroups[0].id] : [],
      traecn_channel: true,
    });
    setResponsesModelDraft("");
    setResponsesSchedulerPriorityInput("");
    setShowResponsesAdd(true);
  };

  const addResponsesModels = (value: string) => {
    const models = value
      .split(/[\n,\r\t]+/)
      .map((model) => model.trim())
      .filter(Boolean);
    if (models.length === 0) return;
    setResponsesForm((form) => ({
      ...form,
      models: [...new Set([...form.models, ...models])],
    }));
    setResponsesModelDraft("");
  };

  const fetchResponsesModels = async () => {
    if (!responsesForm.api_key.trim()) return;
    setResponsesModelsLoading(true);
    try {
      const result = await api.fetchOpenAIResponsesModels({
        base_url: responsesForm.base_url,
        api_key: responsesForm.api_key,
        proxy_url: responsesForm.proxy_url,
      });
      setResponsesForm((form) => ({
        ...form,
        base_url: result.base_url || form.base_url,
        models: result.models ?? [],
      }));
      showToast(t("accounts.openaiModelsFetchSuccess", { count: result.models?.length ?? 0 }));
    } catch (fetchError) {
      showToast(t("accounts.openaiModelsFetchFailed", { error: getErrorMessage(fetchError) }), "error");
    } finally {
      setResponsesModelsLoading(false);
    }
  };

  const addResponsesEditModels = (value: string) => {
    const models = parseLines(value);
    if (models.length === 0) return;
    setResponsesEditForm((form) => ({
      ...form,
      models: [...new Set([...form.models, ...models])],
    }));
    setResponsesEditModelDraft("");
  };

  const fetchResponsesEditModels = async () => {
    if (!editing?.openai_responses_api) return;
    setResponsesEditModelsLoading(true);
    try {
      const result = await api.fetchOpenAIResponsesModels({
        account_id: editing.id,
        base_url: responsesEditForm.base_url,
        api_key: responsesEditForm.api_key ?? "",
        proxy_url: responsesEditForm.proxy_url,
      });
      setResponsesEditForm((form) => ({
        ...form,
        base_url: result.base_url || form.base_url,
        models: result.models ?? [],
      }));
      showToast(t("accounts.openaiModelsFetchSuccess", { count: result.models?.length ?? 0 }));
    } catch (fetchError) {
      showToast(t("accounts.openaiModelsFetchFailed", { error: getErrorMessage(fetchError) }), "error");
    } finally {
      setResponsesEditModelsLoading(false);
    }
  };

  const submitResponsesAccount = async () => {
    if (!responsesForm.api_key.trim() || responsesForm.models.length === 0) return;
    const schedulerPriority = parseSchedulerPriorityInput(responsesSchedulerPriorityInput);
    if (!schedulerPriority.valid) {
      showToast(t("accounts.schedulerPriorityRange"), "error");
      return;
    }
    setResponsesAdding(true);
    try {
      const result = await api.addOpenAIResponsesAccount({
        ...responsesForm,
        scheduler_priority: schedulerPriority.value,
      });
      showToast(result.warning || t("traecn.responsesAccountAdded"), result.warning ? "warning" : "success");
      setShowResponsesAdd(false);
      await reload(true);
    } catch (submitError) {
      showToast(t("accounts.addFailed", { error: getErrorMessage(submitError) }), "error");
    } finally {
      setResponsesAdding(false);
    }
  };

  const resetOAuthSession = () => {
    oauthPollRef.current?.abort();
    oauthPollRef.current = null;
    setOauthSession(null);
    setOauthCallbackInput("");
    setOauthClaiming(false);
  };

  const submitAdd = async () => {
    const tokens = parseLines(addForm.refreshTokens);
    if (tokens.length === 0) { showToast(t("traecn.refreshTokenRequired"), "error"); return; }
    const schedulerPriority = parseSchedulerPriorityInput(addForm.schedulerPriority);
    if (!schedulerPriority.valid) {
      showToast(t("accounts.schedulerPriorityRange"), "error");
      return;
    }
    setAdding(true);
    try {
      const result = await api.addTraeCNAccounts({
        name: addForm.name.trim() || undefined,
        refresh_tokens: tokens,
        host: addForm.host.trim() || DEFAULT_HOST,
        proxy_url: addForm.proxyURL.trim(),
        group_ids: addForm.groupIDs,
        enabled: addForm.enabled,
        scheduler_priority: schedulerPriority.value,
      });
      setAddResult(result);
      showToast(t("traecn.importFinished", { success: result.success, failed: result.failed }), result.failed ? "warning" : "success");
      await reload(true);
    } catch (submitError) {
      showToast(getErrorMessage(submitError), "error");
    } finally { setAdding(false); }
  };

  /** 用已就绪的授权会话建号（OAuth 面板唯一会落库的动作）。 */
  const claimOAuthSession = useCallback(async (status: TraeCNOAuthStatusResponse) => {
    if (oauthClaimingRef.current) return;
    oauthClaimingRef.current = true;
    setOauthClaiming(true);
    try {
      const schedulerPriority = parseSchedulerPriorityInput(addFormRef.current.schedulerPriority);
      if (!schedulerPriority.valid) {
        showToast(t("accounts.schedulerPriorityRange"), "error");
        return;
      }
      const result = await api.claimTraeCNOAuthAccount({
        login_id: status.login_id,
        name: addFormRef.current.name.trim() || undefined,
        host: addFormRef.current.host.trim() || DEFAULT_HOST,
        proxy_url: addFormRef.current.proxyURL.trim(),
        group_ids: addFormRef.current.groupIDs,
        enabled: addFormRef.current.enabled,
        scheduler_priority: schedulerPriority.value,
      });
      showToast(t("traecn.oauthClaimed", { id: result.id }), "success");
      if (result.warning) showToast(result.warning, "warning");
      resetOAuthSession();
      setShowAdd(false);
      await reload(true);
    } catch (claimError) {
      showToast(getErrorMessage(claimError), "error");
    } finally {
      oauthClaimingRef.current = false;
      setOauthClaiming(false);
    }
  }, [addFormRef, reload, showToast, t]);

  /** 轮询授权状态：ready 自动建号，error/expired 停在面板上显示原因。 */
  const pollOAuthStatus = useCallback(async (loginId: string) => {
    const controller = new AbortController();
    oauthPollRef.current?.abort();
    oauthPollRef.current = controller;
    for (;;) {
      if (controller.signal.aborted) return;
      let status: TraeCNOAuthStatusResponse;
      try {
        status = await api.getTraeCNOAuthStatus(loginId);
      } catch (pollError) {
        if (!controller.signal.aborted) showToast(getErrorMessage(pollError), "error");
        return;
      }
      if (controller.signal.aborted) return;
      setOauthSession((current) => (current ? { ...current, ...status } : current));
      if (status.state === "ready") {
        if (status.account?.warning) showToast(status.account.warning, "warning");
        await claimOAuthSession(status);
        return;
      }
      if (status.state === "error" || status.state === "expired") return;
      const wait = Math.max(1, status.interval_seconds || 2) * 1000;
      await new Promise((resolve) => window.setTimeout(resolve, wait));
    }
  }, [claimOAuthSession, showToast]);

  const startOAuth = async () => {
    setOauthBusy(true);
    setAddResult(null);
    try {
      const session = await api.startTraeCNOAuth({
        name: addForm.name.trim() || undefined,
        host: addForm.host.trim() || DEFAULT_HOST,
        proxy_url: addForm.proxyURL.trim(),
        callback_base: typeof window !== "undefined" ? window.location.origin : undefined,
      });
      setOauthSession({
        login_id: session.login_id,
        state: "pending",
        verification_uri: session.verification_uri,
        callback_url: session.callback_url,
        expires_in: session.expires_in,
        interval_seconds: session.interval_seconds,
      });
      // 故意不自动打开浏览器：管理员要在自己的指纹浏览器里登录，避免真实浏览器指纹
      // 被记录。这里只把授权链接交给用户复制。
      void pollOAuthStatus(session.login_id);
    } catch (startError) {
      showToast(getErrorMessage(startError), "error");
    } finally { setOauthBusy(false); }
  };

  const completeOAuthManually = async () => {
    if (!oauthSession || !oauthCallbackInput.trim()) return;
    setOauthBusy(true);
    try {
      await api.completeTraeCNOAuth({ login_id: oauthSession.login_id, callback: oauthCallbackInput.trim() });
      setOauthCallbackInput("");
      void pollOAuthStatus(oauthSession.login_id);
    } catch (completeError) {
      showToast(getErrorMessage(completeError), "error");
    } finally { setOauthBusy(false); }
  };

  const submitJSONImport = async (indices?: number[]) => {
    const picked = indices ?? Array.from(jsonSelected);
    if (!jsonText.trim()) { showToast(t("traecn.jsonRequired"), "error"); return; }
    if (picked.length === 0) { showToast(t("traecn.jsonNothingSelected"), "error"); return; }
    const accounts = selectTraeCNImportEntries(jsonText, picked);
    if (accounts.length === 0) { showToast(t("traecn.jsonNothingSelected"), "error"); return; }
    const schedulerPriority = parseSchedulerPriorityInput(addForm.schedulerPriority);
    if (!schedulerPriority.valid) {
      showToast(t("accounts.schedulerPriorityRange"), "error");
      return;
    }
    setImporting(true);
    setAdding(true);
    try {
      const result = await api.importTraeCNJSON({
        accounts,
        name: addForm.name.trim() || undefined,
        host: addForm.host.trim() || DEFAULT_HOST,
        proxy_url: addForm.proxyURL.trim(),
        group_ids: addForm.groupIDs,
        enabled: addForm.enabled,
        scheduler_priority: schedulerPriority.value,
      });
      setAddResult(result);
      showToast(t("traecn.importFinished", { success: result.success, failed: result.failed }), result.failed ? "warning" : "success");
      if (result.success > 0) {
        setShowJSONImport(false);
        setShowAdd(false);
        setJsonText("");
        setJsonPreview({ items: [] });
        setJsonSelected(new Set());
      }
      await reload(true);
    } catch (importError) {
      showToast(getErrorMessage(importError), "error");
    } finally {
      setImporting(false);
      setAdding(false);
    }
  };

  const pageIDs = useMemo(() => accounts.map((account) => account.id), [accounts]);

  const toggleSelect = (id: number, checked: boolean) => {
    setSelectedIDs((current) => {
      const next = new Set(current);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  const toggleSelectPage = (checked: boolean) => {
    setSelectedIDs((current) => {
      const next = new Set(current);
      for (const id of pageIDs) {
        if (checked) next.add(id);
        else next.delete(id);
      }
      return next;
    });
  };

  const downloadAccounts = async (ids?: number[]) => {
    setExporting(true);
    try {
      const { blob, filename } = await api.exportTraeCNAccounts(ids);
      downloadBlob(blob, filename || `traecn-accounts-${Date.now()}.json`);
      showToast(ids && ids.length > 0 ? t("traecn.exportedSelected", { count: ids.length }) : t("traecn.exported"));
    } catch (exportError) {
      showToast(getErrorMessage(exportError), "error");
    } finally { setExporting(false); }
  };

  // 导出全部；导出选中走 downloadAccounts(ids)（后端支持 ids 过滤）。
  const exportAccounts = () => downloadAccounts();

  const exportAccountsSelected = () => downloadAccounts(Array.from(selectedIDs));

  /** 批量删除勾选的账号；走通用批量删除接口，删除前必须二次确认。 */
  const deleteSelected = async () => {
    const ids = Array.from(selectedIDs);
    if (ids.length === 0) return;
    const ok = await confirm({
      title: t("traecn.batchDeleteTitle"),
      description: t("traecn.batchDeleteDesc", { count: ids.length }),
      tone: "destructive",
      confirmVariant: "destructive",
      confirmText: t("common.confirm"),
    });
    if (!ok) return;
    setBatchDeleting(true);
    try {
      const result = await api.batchDeleteAccounts(ids);
      const success = result.success ?? result.deleted ?? ids.length;
      const failed = result.failed ?? 0;
      showToast(t("traecn.batchDeleteDone", { success, failed }), failed > 0 ? "warning" : "success");
      setSelectedIDs(new Set());
      await reload(true);
    } catch (deleteError) {
      showToast(t("traecn.batchDeleteFailed", { error: getErrorMessage(deleteError) }), "error");
    } finally {
      setBatchDeleting(false);
    }
  };

  /** 解析 JSON 并生成可勾选的导入预览（与后端同一套宽容规则）。 */
  const refreshJSONPreview = useCallback((raw: string) => {
    const parsed = parseTraeCNImportJSON(raw);
    setJsonPreview(parsed);
    setJsonSelected(new Set(parsed.items.filter((item) => !item.problem).map((item) => item.index)));
  }, []);

  const openJSONImport = () => {
    setAddResult(null);
    setJsonText("");
    setJsonPreview({ items: [] });
    setJsonSelected(new Set());
    setShowJSONImport(true);
  };

  const toggleJSONItem = (index: number, checked: boolean) => {
    setJsonSelected((current) => {
      const next = new Set(current);
      if (checked) next.add(index);
      else next.delete(index);
      return next;
    });
  };

  const toggleAllJSONItems = (checked: boolean) => {
    setJsonSelected(new Set(checked ? jsonPreview.items.filter((item) => !item.problem).map((item) => item.index) : []));
  };

  const handleCopy = async (value: string) => {
    try {
      await copyText(value);
      showToast(t("common.copied"), "success");
    } catch {
      showToast(t("common.copyFailed"), "error");
    }
  };

  const readJSONFile = async (file: File) => {
    try {
      const text = await file.text();
      setJsonText(text);
      refreshJSONPreview(text);
      showToast(t("traecn.jsonFileLoaded", { name: file.name }));
    } catch (readError) {
      showToast(getErrorMessage(readError), "error");
    }
  };

  const openEdit = async (account: AccountRow) => {
    if (account.openai_responses_api) {
      setBusy({ id: account.id, action: "edit" });
      try {
        const detail = await api.getAccount(account.id);
        setResponsesEditForm({
          name: detail.name ?? "",
          base_url: detail.base_url ?? "https://api.openai.com",
          api_key: "",
          balance_query_url: detail.balance_query_url ?? "",
          models: detail.models ?? [],
          group_ids: detail.group_ids ?? [],
          model_mapping: detail.model_mapping ?? "",
          codex_client_metadata_mode: detail.codex_client_metadata_mode ?? "auto",
          codex_passthrough_mode: detail.codex_passthrough_mode ?? "off",
          responses_upstream_transport: detail.responses_upstream_transport ?? "http",
          proxy_url: detail.proxy_url ?? "",
          custom_headers: detail.custom_headers ?? null,
          scheduler_priority: detail.scheduler_priority ?? null,
        });
        setResponsesEditModelDraft("");
        setResponsesEditPriorityInput(formatSchedulerPriorityInput(detail.scheduler_priority));
        setEditing(detail);
      } catch (loadError) {
        showToast(getErrorMessage(loadError), "error");
      } finally {
        setBusy(null);
      }
      return;
    }
    setEditing(account);
    setEditForm({
      name: account.name ?? "",
      host: account.traecn_host || DEFAULT_HOST,
      proxyURL: account.proxy_url ?? "",
      groupIDs: account.group_ids ?? [],
      creditsPool: account.traecn_credits_pool ?? "auto",
      schedulerPriority: formatSchedulerPriorityInput(account.scheduler_priority),
    });
  };

  const submitEdit = async () => {
    if (!editing) return;
    if (editing.openai_responses_api) {
      if (!responsesEditForm.base_url.trim() || responsesEditForm.models.length === 0) {
        showToast(t("accounts.openaiAccountInvalid"), "error");
        return;
      }
      const schedulerPriority = parseSchedulerPriorityInput(responsesEditPriorityInput);
      if (!schedulerPriority.valid) {
        showToast(t("accounts.schedulerPriorityRange"), "error");
        return;
      }
      setSaving(true);
      try {
        await api.updateOpenAIResponsesAccount(editing.id, {
          ...responsesEditForm,
          name: responsesEditForm.name?.trim() ?? "",
          base_url: responsesEditForm.base_url.trim(),
          api_key: responsesEditForm.api_key?.trim() || undefined,
          proxy_url: responsesEditForm.proxy_url.trim(),
          models: responsesEditForm.models,
          group_ids: responsesEditForm.group_ids ?? [],
          scheduler_priority: schedulerPriority.value,
        });
        showToast(t("accounts.openaiAccountSaveSuccess"), "success");
        setEditing(null);
        await reload(true);
      } catch (saveError) {
        showToast(t("accounts.openaiAccountSaveFailed", { error: getErrorMessage(saveError) }), "error");
      } finally {
        setSaving(false);
      }
      return;
    }
    const schedulerPriority = parseSchedulerPriorityInput(editForm.schedulerPriority);
    if (!schedulerPriority.valid) {
      showToast(t("accounts.schedulerPriorityRange"), "error");
      return;
    }
    setSaving(true);
    try {
      await api.updateTraeCNAccount(editing.id, {
        name: editForm.name.trim(),
        host: editForm.host.trim() || DEFAULT_HOST,
        proxy_url: editForm.proxyURL.trim(),
        group_ids: editForm.groupIDs,
        credits_pool: editForm.creditsPool,
        scheduler_priority: schedulerPriority.value,
      });
      showToast(t("traecn.editSuccess"), "success");
      setEditing(null);
      await reload(true);
    } catch (saveError) { showToast(getErrorMessage(saveError), "error"); }
    finally { setSaving(false); }
  };

  const runAccountAction = async (account: AccountRow, action: "refresh" | "syncModels" | "toggle" | "delete" | "checkin") => {
    if (action === "delete") {
      const ok = await confirm({ title: t("traecn.deleteTitle"), description: t("traecn.deleteDescription", { account: accountLabel(account) }), tone: "destructive", confirmVariant: "destructive", confirmText: t("common.confirm") });
      if (!ok) return;
    }
    setBusy({ id: account.id, action });
    try {
      if (action === "refresh") {
        await api.refreshTraeCNAccount(account.id);
        await refreshCredits(account.id);
      }
      else if (action === "syncModels") await api.syncAccountModelsUpstream(account.id);
      else if (action === "checkin") {
        const result = await api.checkinTraeCNAccount(account.id);
        showToast(result.message || t("traecn.checkinSuccess"), "success");
        await refreshCredits(account.id);
        await reload(true);
        return;
      }
      else if (action === "toggle") await api.toggleAccountEnabled(account.id, account.enabled === false);
      else await api.deleteAccount(account.id);
      showToast(t(`traecn.${action === "refresh" ? "refreshSuccess" : action === "syncModels" ? "syncModelsSuccess" : action === "toggle" ? (account.enabled === false ? "enableSuccess" : "disableSuccess") : "deleteSuccess"}`), "success");
      await reload(true);
    } catch (actionError) { showToast(getErrorMessage(actionError), "error"); }
    finally { setBusy(null); }
  };

  /** JSON 导入面板：粘贴/选文件 -> 预览 -> 勾选要导入的条目。 */
  const renderJSONImportPanel = () => (
    <div className="space-y-3">
      <div className="rounded-lg border border-primary/20 bg-primary/5 px-3 py-2 text-xs leading-relaxed text-muted-foreground">{t("traecn.jsonHint")}</div>
      <div className="flex flex-wrap items-center gap-2">
        <Button variant="outline" size="sm" onClick={() => jsonFileRef.current?.click()}>
          <Upload className="size-3.5" />
          {t("traecn.jsonChooseFile")}
        </Button>
        <Button variant="ghost" size="sm" onClick={() => { setJsonText(""); setJsonPreview({ items: [] }); setJsonSelected(new Set()); }} disabled={!jsonText}>
          <X className="size-3.5" />
          {t("traecn.jsonClear")}
        </Button>
        <input
          ref={jsonFileRef}
          type="file"
          accept="application/json,.json"
          className="hidden"
          onChange={(event) => {
            const file = event.target.files?.[0];
            event.target.value = "";
            if (file) void readJSONFile(file);
          }}
        />
      </div>
      <textarea
        value={jsonText}
        onChange={(event) => { setJsonText(event.target.value); refreshJSONPreview(event.target.value); }}
        placeholder={t("traecn.jsonPlaceholder")}
        className="min-h-32 w-full resize-y rounded-md border border-input bg-transparent px-3 py-2 font-mono text-xs outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50"
      />
      {jsonPreview.error ? (
        <p className="text-xs text-destructive">{t(`traecn.jsonError_${jsonPreview.error}`)}</p>
      ) : null}
      {jsonPreview.items.length > 0 ? (
        <div className="space-y-2">
          <div className="flex items-center justify-between">
            <label className="flex items-center gap-2 text-xs font-semibold text-muted-foreground">
              <input
                type="checkbox"
                className="size-4 accent-primary"
                checked={jsonSelected.size > 0 && jsonSelected.size === jsonPreview.items.filter((item) => !item.problem).length}
                onChange={(event) => toggleAllJSONItems(event.target.checked)}
              />
              {t("traecn.jsonPreviewTitle", { total: jsonPreview.items.length })}
            </label>
            <span className="text-[11px] text-muted-foreground">{t("traecn.jsonSelectedCount", { count: jsonSelected.size })}</span>
          </div>
          <div className="max-h-56 overflow-y-auto rounded-lg border border-border">
            {jsonPreview.items.map((item) => (
              <label
                key={item.index}
                className={cn(
                  "flex items-start gap-2 border-b border-border/60 px-3 py-2 last:border-0",
                  item.problem ? "opacity-50" : "cursor-pointer hover:bg-muted/40",
                )}
              >
                <input
                  type="checkbox"
                  className="mt-0.5 size-4 accent-primary"
                  disabled={Boolean(item.problem)}
                  checked={jsonSelected.has(item.index)}
                  onChange={(event) => toggleJSONItem(item.index, event.target.checked)}
                />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-xs font-medium">{traeCNImportPreviewLabel(item)}</span>
                  <span className="mt-0.5 block truncate font-mono text-[10px] text-muted-foreground" title={item.refresh_token}>
                    {item.name ? `${item.name} · ` : ""}RT {item.refresh_token ? `${item.refresh_token.slice(0, 8)}…` : "—"}
                    {item.machine_id ? ` · 设备码 ${item.machine_id.slice(0, 8)}…` : ""}
                  </span>
                  {item.problem ? (
                    <span className="mt-0.5 block text-[10px] text-destructive">{t(`traecn.jsonIssue_${item.problem}`)}</span>
                  ) : null}
                </span>
              </label>
            ))}
          </div>
        </div>
      ) : null}
    </div>
  );

  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const currentPage = Math.min(page, totalPages);
  const normalCount = summary?.normal ?? accounts.filter((account) => account.enabled !== false && account.status !== "error").length;
  const schedulingCount = summary?.active ?? accounts.filter((account) => account.enabled !== false && account.status !== "error").length;
  const rateLimitedCount = summary?.rateLimited ?? 0;
  const disabledCount = summary?.disabled ?? accounts.filter((account) => account.enabled === false).length;
  const errorCount = summary?.error ?? accounts.filter((account) => account.status === "error").length;
  // 当前页正在处理请求的账号数（用于统计卡 details 与调度视图提示）。
  const dispatchingCount = accounts.filter((account) => (account.active_requests ?? 0) > 0).length;

  const currentTraeCNSelector = useMemo<AccountOperationSelector>(() => ({
    channel: "traecn",
    search: debouncedSearch || undefined,
    status: status === "all" ? undefined : status,
  }), [debouncedSearch, status]);
  const hasActiveTraeCNFilters = Boolean(debouncedSearch || status !== "all");

  const handleBatchTest = async (testIds?: number[]) => {
    if (batchOperationRef.current || batchActionsBusy) return;
    if (total === 0 && selectedIDs.size === 0 && !testIds?.length) return;

    // 必须显式传 ids 或 channel=traecn 的 selector，否则会连其它渠道一起测。
    let ids: number[] | null = null;
    if (testIds && testIds.length > 0) {
      ids = testIds;
    } else if (selectedIDs.size > 0) {
      ids = Array.from(selectedIDs);
    } else if (hasActiveTraeCNFilters) {
      const confirmed = await confirm({
        title: t("traecn.batchTestFilteredTitle"),
        description: t("traecn.batchTestFilteredDesc", { count: total }),
        confirmText: t("accounts.batchTest"),
      });
      if (!confirmed) return;
    } else {
      const confirmed = await confirm({
        title: t("traecn.batchTestAllTitle"),
        description: t("traecn.batchTestAllDesc", { count: total }),
        confirmText: t("accounts.batchTest"),
        tone: "destructive",
        confirmVariant: "destructive",
      });
      if (!confirmed) return;
    }
    if (ids && ids.length === 0) return;
    if (batchOperationRef.current) return;

    batchOperationRef.current = true;
    setBatchTesting(true);
    try {
      const result = await runStreamingOperation(
        "/accounts/batch-test?stream=true",
        ids ? { ids } : { selector: currentTraeCNSelector },
        t("accounts.batchTestProgressTitle"),
      );
      if (!result) throw new Error(t("accounts.connectionEndedUnexpectedly"));
      showToast(
        t("accounts.batchTestDone", {
          success: result.success ?? 0,
          banned: result.banned ?? 0,
          rateLimited: result.rate_limited ?? 0,
          failed: result.failed ?? 0,
        }),
        result.failed || result.banned || result.rate_limited ? "warning" : "success",
      );
      await reload(true);
    } catch (testError) {
      showToast(t("accounts.batchTestFailed", { error: getErrorMessage(testError) }), "error");
    } finally {
      batchOperationRef.current = false;
      setBatchTesting(false);
    }
  };

  const toggleSort = (key: SortKey) => {
    if (sortKey === key) {
      setSortDir((dir) => (dir === "desc" ? "asc" : "desc"));
    } else {
      setSortKey(key);
      setSortDir("desc");
    }
    setPage(1);
  };

  // 批量签到：勾选时只签所选，否则签当前筛选结果；没有筛选才要求全量确认。
  const handleBatchCheckin = async (checkinIDs?: number[]) => {
    if (batchOperationRef.current || batchActionsBusy) return;
    if (total === 0 && selectedIDs.size === 0 && !checkinIDs?.length) return;

    const ids = checkinIDs?.length ? checkinIDs : Array.from(selectedIDs);
    const scope = ids.length > 0 ? ids : null;
    const confirmed = await confirm(
      scope ? {
        title: t("traecn.batchCheckinTitle"),
        description: t("traecn.batchCheckinDesc", { count: scope.length }),
        confirmText: t("traecn.batchCheckin"),
      } : {
        title: t("traecn.batchCheckinAllTitle"),
        description: t("traecn.batchCheckinAllDesc", { count: total }),
        confirmText: t("traecn.batchCheckin"),
      },
    );
    if (!confirmed || batchOperationRef.current) return;

    batchOperationRef.current = true;
    setBatchCheckingIn(true);
    try {
      const result = await runStreamingOperation(
        "/accounts/traecn/batch-checkin?stream=true",
        scope ? { ids: scope } : { selector: currentTraeCNSelector },
        t("traecn.batchCheckinProgressTitle"),
      );
      if (!result) throw new Error(t("accounts.connectionEndedUnexpectedly"));
      showToast(
        t("traecn.batchCheckinDone", { success: result.success ?? 0, failed: result.failed ?? 0 }),
        result.failed ? "warning" : "success",
      );
      await reload(true);
    } catch (checkinError) {
      showToast(t("traecn.batchCheckinFailed", { error: getErrorMessage(checkinError) }), "error");
    } finally {
      batchOperationRef.current = false;
      setBatchCheckingIn(false);
    }
  };

  const handleBatchSyncModels = async (syncIDs?: number[]) => {
    if (batchOperationRef.current || batchActionsBusy) return;
    const operation = buildTraeCNModelSyncScope(syncIDs ?? Array.from(selectedIDs), currentTraeCNSelector, total);
    if (operation.count === 0) return;
    const confirmed = await confirm({
      title: t(`traecn.batchSyncModelsConfirm.${operation.scope}Title`),
      description: t(`traecn.batchSyncModelsConfirm.${operation.scope}Description`, { count: operation.count }),
      confirmText: t("traecn.batchSyncModels"),
    });
    if (!confirmed || batchOperationRef.current) return;

    batchOperationRef.current = true;
    setBatchSyncingModels(true);
    try {
      const result = await runStreamingOperation(
        "/accounts/traecn/batch-sync-models?stream=true",
        operation.body,
        t("traecn.batchSyncModelsProgressTitle"),
      );
      if (!result) throw new Error(t("accounts.connectionEndedUnexpectedly"));
      showToast(
        t("traecn.batchSyncModelsDone", { success: result.success ?? 0, failed: result.failed ?? 0 }),
        result.failed ? "warning" : "success",
      );
    } catch (syncError) {
      closeOperationProgress();
      showToast(t("traecn.batchSyncModelsFailed", { error: getErrorMessage(syncError) }), "error");
    } finally {
      // A failed or interrupted stream may still have updated some accounts.
      // Refresh both snapshots, including on partial failure, before unlocking batch actions.
      try {
        await Promise.all([reload(true), reloadModels()]);
      } catch (reloadError) {
        showToast(t("traecn.batchSyncModelsReloadFailed", { error: getErrorMessage(reloadError) }), "error");
      } finally {
        batchOperationRef.current = false;
        setBatchSyncingModels(false);
      }
    }
  };

  const renderSortHead = (key: SortKey, label: string) => (
    <TableHead className="text-[13px] font-semibold">
      <button
        type="button"
        onClick={() => toggleSort(key)}
        className={cn(
          "inline-flex items-center gap-1.5 rounded outline-none transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50",
          sortKey === key && "text-foreground",
        )}
      >
        {label}
        {sortKey === key ? (
          sortDir === "desc" ? <ArrowDown className="size-3" /> : <ArrowUp className="size-3" />
        ) : (
          <ArrowUpDown className="size-3 opacity-50" />
        )}
      </button>
    </TableHead>
  );

  return (
    <div className="space-y-4">
      <OperationProgressToast progress={operationProgress} onClose={closeOperationProgress} />
      <OperationResultsModal
        state={operationResults}
        accounts={accounts}
        channel="traecn"
        onClose={closeOperationResults}
      />
      <PageHeader
        title={t("traecn.pageTitle")}
        description={t("traecn.pageDescription")}
        titleAdornment={headerSlot}
        onRefresh={() => void reload()}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              onClick={() => void handleBatchSyncModels()}
              disabled={batchActionsBusy || loading || search.trim() !== debouncedSearch || (total === 0 && selectedIDs.size === 0)}
              title={t("traecn.batchSyncModels")}
              aria-label={t("traecn.batchSyncModels")}
            >
              {batchSyncingModels ? <Loader2 className="size-4 animate-spin" /> : <ListRestart className="size-4" />}
              <span className="hidden sm:inline">{batchSyncingModels ? t("traecn.batchSyncModelsRunning") : t("traecn.batchSyncModels")}</span>
            </Button>
            <Button
              variant="outline"
              onClick={() => void handleBatchCheckin()}
              disabled={batchActionsBusy || loading || (total === 0 && selectedIDs.size === 0)}
              title={t("traecn.batchCheckin")}
            >
              {batchCheckingIn ? <Loader2 className="size-4 animate-spin" /> : <CalendarCheck className="size-4" />}
              <span className="hidden sm:inline">{batchCheckingIn ? t("traecn.batchCheckinRunning") : t("traecn.batchCheckin")}</span>
            </Button>
            <Button
              variant="outline"
              onClick={() => void handleBatchTest()}
              disabled={batchActionsBusy || loading || (total === 0 && selectedIDs.size === 0)}
              title={t("accounts.batchTest")}
            >
              {batchTesting ? <Loader2 className="size-4 animate-spin" /> : <FlaskConical className="size-4" />}
              <span className="hidden sm:inline">
                {batchTesting ? t("accounts.batchTesting") : t("accounts.testConnection")}
              </span>
            </Button>
            <Button variant="outline" onClick={openJSONImport} disabled={importing}>
              <Upload className="size-4" />
              {t("traecn.importJSONBtn")}
            </Button>
            <Button variant="outline" onClick={() => void exportAccounts()} disabled={exporting} title={t("traecn.exportAllHint")}>
              {exporting ? <Loader2 className="size-4 animate-spin" /> : <Download className="size-4" />}
              {t("traecn.exportAccounts")}
            </Button>
            <Button variant="outline" onClick={openResponsesAdd}><Plus className="size-4" />{t("traecn.addResponsesAccount")}</Button>
            <Button onClick={openAdd}><Plus className="size-4" />{t("traecn.addAccount")}</Button>
          </div>
        }
      />

      <div className="flex flex-wrap justify-end gap-2">
        <Button variant="outline" size="sm" onClick={() => setShowConversion(true)}><BarChart3 className="size-3.5" />{t("traecn.modelConversion")}</Button>
        <Button asChild variant="link" size="sm">
          <Link to="/settings?tab=traecn"><CalendarCheck className="size-3.5" />{t("traecn.modelSyncSettings")}</Link>
        </Button>
      </div>

      <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3 xl:grid-cols-6">
        <CompactStat label={t("traecn.statTotal")} value={summary?.total ?? total} tone="neutral" />
        <CompactStat label={t("traecn.statNormal")} value={normalCount} tone="success" active={status === "normal"} onClick={() => setStatus(status === "normal" ? "all" : "normal")} />
        <CompactStat
          label={t("traecn.statScheduling")}
          chipLabel={t("traecn.filterScheduling")}
          value={schedulingCount}
          tone="warning"
          active={status === "scheduling"}
          details={[{ label: t("traecn.statDispatching"), value: dispatchingCount }]}
          onClick={() => setStatus(status === "scheduling" ? "all" : "scheduling")}
        />
        <CompactStat
          label={t("traecn.statRateLimited")}
          chipLabel={t("traecn.filterRateLimited")}
          value={rateLimitedCount}
          tone="warning"
          active={status === "rate_limited"}
          onClick={() => setStatus(status === "rate_limited" ? "all" : "rate_limited")}
        />
        <CompactStat label={t("traecn.statDisabled")} value={disabledCount} tone="warning" active={status === "disabled"} onClick={() => setStatus(status === "disabled" ? "all" : "disabled")} />
        <CompactStat label={t("traecn.statError")} value={errorCount} tone="danger" active={status === "error"} onClick={() => setStatus(status === "error" ? "all" : "error")} />
      </div>

      <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div className="relative min-w-0 flex-1 sm:max-w-sm">
          <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input className="pl-9" value={search} onChange={(event) => setSearch(event.target.value)} placeholder={t("traecn.searchPlaceholder")} />
        </div>
        <Select value={status} onValueChange={(value) => setStatus(TRAECN_STATUS_FILTER_ALIASES[value] ?? (value as StatusFilter))} options={[
          { value: "all", label: t("traecn.filterAll") },
          { value: "normal", label: t("traecn.filterNormal") },
          { value: "scheduling", label: t("traecn.filterScheduling") },
          { value: "rate_limited", label: t("traecn.filterRateLimited") },
          { value: "disabled", label: t("traecn.filterDisabled") },
          { value: "error", label: t("traecn.filterError") },
        ]} className="sm:w-36" compact />
      </div>

      {selectedIDs.size > 0 ? (
        <div className="sticky top-2 z-20 flex flex-col gap-2 rounded-xl border border-primary/20 bg-card/95 px-3 py-2 shadow-lg backdrop-blur-sm sm:flex-row sm:items-center sm:justify-between">
          <span className="text-sm font-medium">{t("traecn.selectedCount", { count: selectedIDs.size })}</span>
          <div className="flex flex-wrap items-center gap-2 sm:justify-end">
            <Button variant="outline" size="sm" onClick={() => void handleBatchSyncModels(Array.from(selectedIDs))} disabled={batchActionsBusy} title={t("traecn.batchSyncModels")} aria-label={t("traecn.batchSyncModels")}>
              {batchSyncingModels ? <Loader2 className="size-3.5 animate-spin" /> : <ListRestart className="size-3.5" />}
              <span className="hidden sm:inline">{batchSyncingModels ? t("traecn.batchSyncModelsRunning") : t("traecn.batchSyncModels")}</span>
            </Button>
            <Button variant="outline" size="sm" onClick={() => void handleBatchCheckin(Array.from(selectedIDs))} disabled={batchActionsBusy}>
              {batchCheckingIn ? <Loader2 className="size-3.5 animate-spin" /> : <CalendarCheck className="size-3.5" />}
              <span className="hidden sm:inline">{batchCheckingIn ? t("traecn.batchCheckinRunning") : t("traecn.batchCheckin")}</span>
            </Button>
            <Button variant="outline" size="sm" onClick={() => void handleBatchTest(Array.from(selectedIDs))} disabled={batchActionsBusy}>
              {batchTesting ? <Loader2 className="size-3.5 animate-spin" /> : <FlaskConical className="size-3.5" />}
              <span className="hidden sm:inline">{batchTesting ? t("accounts.batchTesting") : t("accounts.batchTest")}</span>
            </Button>
            <Button variant="outline" size="sm" onClick={() => void exportAccountsSelected()} disabled={exporting || batchDeleting}>
              {exporting ? <Loader2 className="size-3.5 animate-spin" /> : <Download className="size-3.5" />}
              {t("traecn.exportSelected", { count: selectedIDs.size })}
            </Button>
            <Button variant="destructive" size="sm" onClick={() => void deleteSelected()} disabled={batchActionsBusy || exporting}>
              {batchDeleting ? <Loader2 className="size-3.5 animate-spin" /> : <Trash2 className="size-3.5" />}
              {t("traecn.batchDelete")}
            </Button>
            <Button variant="ghost" size="sm" onClick={() => setSelectedIDs(new Set())} disabled={batchDeleting}>
              {t("traecn.cancelSelection")}
            </Button>
          </div>
        </div>
      ) : null}

      <StateShell
        variant="section"
        loading={loading}
        error={error}
        onRetry={() => void reload()}
        loadingTitle={t("traecn.loadingTitle")}
        loadingDescription={t("traecn.loadingDescription")}
        errorTitle={t("traecn.errorTitle")}
        isEmpty={!loading && accounts.length === 0}
        emptyTitle={total === 0 ? t("traecn.emptyTitle") : t("traecn.noMatchesTitle")}
        emptyDescription={total === 0 ? t("traecn.emptyDescription") : t("traecn.noMatchesDescription")}
      >
        <div className="hidden data-table-shell md:block">
          <Table className="[&_td]:px-3 [&_th]:px-3 [&_td]:py-3">
            <TableHeader>
              <TableRow>
                <TableHead className="w-10">
                  <input
                    type="checkbox"
                    className="size-4 accent-primary"
                    aria-label={t("traecn.selectAllOnPage")}
                    checked={pageIDs.length > 0 && pageIDs.every((id) => selectedIDs.has(id))}
                    ref={(node) => {
                      if (node) node.indeterminate = pageIDs.some((id) => selectedIDs.has(id)) && !pageIDs.every((id) => selectedIDs.has(id));
                    }}
                    onChange={(event) => toggleSelectPage(event.target.checked)}
                  />
                </TableHead>
                <TableHead className="text-[13px] font-semibold">{t("traecn.columnAccount")}</TableHead>
                {renderSortHead("priority", t("accounts.schedulerPriorityColumn"))}
                <TableHead className="text-[13px] font-semibold">{t("traecn.columnModels")}</TableHead>
                <TableHead className="text-[13px] font-semibold">{t("traecn.columnCredits")}</TableHead>
                <TableHead className="text-[13px] font-semibold" title={t("traecn.gatewayUSDHint")}>{t("traecn.gatewayUSD")}</TableHead>
                <TableHead className="text-[13px] font-semibold">{t("traecn.columnEndpoint")}</TableHead>
                <TableHead className="text-[13px] font-semibold">{t("traecn.columnGroups")}</TableHead>
                {renderSortHead("importTime", t("accounts.importTime"))}
                <TableHead className="text-[13px] font-semibold">{t("traecn.columnStatus")}</TableHead>
                <TableHead className="text-right text-[13px] font-semibold">{t("traecn.columnActions")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {accounts.map((account) => {
                const accountBusy = busy?.id === account.id
                  ? busy.action
                  : testingAccount?.id === account.id
                    ? "test"
                    : null;
                return (
                  <TableRow key={account.id} className={cn(account.enabled === false && "opacity-60")}>
                    <TableCell className="align-top">
                      <input
                        type="checkbox"
                        className="size-4 accent-primary"
                        aria-label={t("traecn.selectAccount", { name: accountLabel(account) })}
                        checked={selectedIDs.has(account.id)}
                        onChange={(event) => toggleSelect(account.id, event.target.checked)}
                      />
                    </TableCell>
                    <TableCell className="max-w-[220px]">
                      <div className="truncate font-semibold" title={accountLabel(account)}>{accountLabel(account)}</div>
                      <div className="mt-0.5 truncate font-mono text-[11px] text-muted-foreground" title={account.email || `ID ${account.id}`}>
                        {account.email || `ID ${account.id}`}
                      </div>
                      {account.traecn_checkin_date ? (
                        <div className="mt-0.5 truncate text-[10px] text-muted-foreground" title={account.traecn_checkin_result || ""}>
                          {t("traecn.checkinLast", { date: account.traecn_checkin_date, credits: account.traecn_checkin_credits ?? 0 })}
                        </div>
                      ) : null}
                      <button
                        type="button"
                        onClick={() => void handleCopy(account.traecn_machine_id || account.traecn_device_id || "")}
                        disabled={!account.traecn_machine_id && !account.traecn_device_id}
                        title={account.traecn_machine_id || account.traecn_device_id || ""}
                        className="mt-0.5 flex items-center gap-1 truncate font-mono text-[10px] text-muted-foreground transition-colors hover:text-foreground disabled:cursor-default disabled:hover:text-muted-foreground"
                      >
                        <Fingerprint className="size-3 shrink-0" />
                        {t("traecn.deviceCode", { code: shortDeviceCode(account.traecn_device_id || account.traecn_machine_id) })}
                      </button>
                    </TableCell>
                    <TableCell className="align-top">
                      <TraeCNSchedulerPriorityBadge account={account} />
                    </TableCell>
                    <TableCell className="align-top">
                      <TraeCNModelsCell account={account} catalog={models} onOpen={() => setModelsAccount(account)} />
                    </TableCell>
                    <TableCell><TraeCNCreditsCell state={creditStates[account.id]} onRefresh={() => void refreshCredits(account.id)} /></TableCell>
                    <TableCell>{usageButton(account)}</TableCell>
                    <TableCell className="max-w-[240px]">
                      <div className="truncate font-mono text-xs" title={account.traecn_host || DEFAULT_HOST}>{account.traecn_host || DEFAULT_HOST}</div>
                      {account.proxy_url ? <div className="mt-0.5 truncate text-[11px] text-muted-foreground" title={account.proxy_url}>{account.proxy_url}</div> : <div className="mt-0.5 text-[11px] text-muted-foreground">{t("traecn.noProxy")}</div>}
                    </TableCell>
                    <TableCell><GroupChips account={account} groups={traeGroups} /></TableCell>
                    <TableCell className="whitespace-nowrap">
                      <div className="text-xs tabular-nums">{formatBeijingTime(account.created_at)}</div>
                      <time className="mt-0.5 block text-[11px] tabular-nums text-muted-foreground" dateTime={account.updated_at} title={formatBeijingTime(account.updated_at)}>
                        {formatRelativeTime(account.updated_at)}
                      </time>
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-1.5">
                        <StatusBadge status={account.status} />
                        <TraeCNConcurrencyBadge account={account} />
                        {(() => {
                          const badgeKey = traeCNCreditsBadgeKey(creditStates[account.id]?.data
                            ? traeCNCreditsAvailability(account.traecn_credits_pool, creditStates[account.id]?.data?.pools)
                            : account.traecn_credits_state);
                          return (<>
                            {badgeKey ? <Badge variant={badgeKey === "traecn.creditsExhaustedBadge" ? "destructive" : "outline"} title={t("traecn.creditsStateHint")}>{t(badgeKey)}</Badge> : null}
                            {account.enabled === false ? <Badge variant="outline">{t("traecn.disabledBadge")}</Badge> : null}
                          </>);
                        })()}
                      </div>
                    </TableCell>
                    <TableCell className="text-right">
                      <AccountActions account={account} busy={accountBusy} onTest={() => setTestingAccount(account)} onRefresh={() => void runAccountAction(account, "refresh")} onSyncModels={() => void runAccountAction(account, "syncModels")} onCheckin={() => void runAccountAction(account, "checkin")} onEdit={() => void openEdit(account)} onToggle={() => void runAccountAction(account, "toggle")} onDelete={() => void runAccountAction(account, "delete")} />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </div>

        <div className="grid gap-2 md:hidden">
          {accounts.map((account) => {
            const accountBusy = busy?.id === account.id ? busy.action : null;
            const badgeKey = traeCNCreditsBadgeKey(creditStates[account.id]?.data
              ? traeCNCreditsAvailability(account.traecn_credits_pool, creditStates[account.id]?.data?.pools)
              : account.traecn_credits_state);
            return (
              <article key={account.id} className={cn("rounded-xl border border-border bg-card p-3 shadow-sm", account.enabled === false && "opacity-60")}>
                <div className="flex items-start gap-3">
                  <input
                    type="checkbox"
                    className="mt-1 size-4 accent-primary"
                    aria-label={t("traecn.selectAccount", { name: accountLabel(account) })}
                    checked={selectedIDs.has(account.id)}
                    onChange={(event) => toggleSelect(account.id, event.target.checked)}
                  />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-semibold" title={accountLabel(account)}>{accountLabel(account)}</div>
                    <div className="mt-0.5 truncate font-mono text-[11px] text-muted-foreground" title={account.email || `ID ${account.id}`}>
                      {account.email || `ID ${account.id}`}
                    </div>
                    <button
                      type="button"
                      onClick={() => void handleCopy(account.traecn_machine_id || account.traecn_device_id || "")}
                      disabled={!account.traecn_machine_id && !account.traecn_device_id}
                      title={account.traecn_machine_id || account.traecn_device_id || ""}
                      className="mt-1 flex max-w-full items-center gap-1 truncate font-mono text-[10px] text-muted-foreground transition-colors hover:text-foreground disabled:cursor-default disabled:hover:text-muted-foreground"
                    >
                      <Fingerprint className="size-3 shrink-0" />
                      {t("traecn.deviceCode", { code: shortDeviceCode(account.traecn_device_id || account.traecn_machine_id) })}
                    </button>
                  </div>
                  <div className="flex shrink-0 flex-col items-end gap-1">
                    <StatusBadge status={account.status} />
                    <TraeCNConcurrencyBadge account={account} />
                    <TraeCNSchedulerPriorityBadge account={account} />
                  </div>
                </div>
                <div className="mt-3 space-y-3 border-t border-border pt-3">
                  <TraeCNModelsCell account={account} catalog={models} onOpen={() => setModelsAccount(account)} />
                  <TraeCNCreditsCell state={creditStates[account.id]} onRefresh={() => void refreshCredits(account.id)} />
                  <div className="flex items-center justify-between text-xs"><span>{t("traecn.gatewayUSD")}</span>{usageButton(account)}</div>
                  <div className="space-y-1 text-xs">
                    <div className="truncate font-mono" title={account.traecn_host || DEFAULT_HOST}>{account.traecn_host || DEFAULT_HOST}</div>
                    <div className="truncate text-[11px] text-muted-foreground" title={account.proxy_url || undefined}>
                      {account.proxy_url || t("traecn.noProxy")}
                    </div>
                    <GroupChips account={account} groups={traeGroups} />
                  </div>
                </div>
                <div className="mt-3 flex flex-wrap items-center gap-1.5 border-t border-border pt-2">
                  {badgeKey ? <Badge variant={badgeKey === "traecn.creditsExhaustedBadge" ? "destructive" : "outline"} title={t("traecn.creditsStateHint")}>{t(badgeKey)}</Badge> : null}
                  {account.enabled === false ? <Badge variant="outline">{t("traecn.disabledBadge")}</Badge> : null}
                  <time className="ml-auto text-[10px] text-muted-foreground" dateTime={account.updated_at} title={formatBeijingTime(account.updated_at)}>
                    {formatRelativeTime(account.updated_at)}
                  </time>
                </div>
                <div className="mt-2 flex items-center justify-between gap-2 border-t border-border pt-2">
                  <span className="text-[10px] text-muted-foreground" title={formatBeijingTime(account.created_at)}>
                    {t("accounts.importTime")}: {formatBeijingTime(account.created_at).slice(0, 10)}
                  </span>
                  <AccountActions account={account} busy={accountBusy} onTest={() => setTestingAccount(account)} onRefresh={() => void runAccountAction(account, "refresh")} onSyncModels={() => void runAccountAction(account, "syncModels")} onCheckin={() => void runAccountAction(account, "checkin")} onEdit={() => void openEdit(account)} onToggle={() => void runAccountAction(account, "toggle")} onDelete={() => void runAccountAction(account, "delete")} />
                </div>
              </article>
            );
          })}
        </div>

        <div className="px-0 pb-0 md:px-3 md:pb-3">
          <Pagination page={currentPage} totalPages={totalPages} onPageChange={setPage} totalItems={total} pageSize={pageSize} pageSizeOptions={DEFAULT_PAGE_SIZE_OPTIONS} onPageSizeChange={(next) => { setPageSize(next); setPage(1); }} />
        </div>
      </StateShell>

      <Modal
        show={showJSONImport}
        title={t("traecn.importJSONTitle")}
        contentClassName="sm:max-w-[680px]"
        onClose={() => { if (!importing) setShowJSONImport(false); }}
        footer={
          <>
            <Button variant="outline" onClick={() => setShowJSONImport(false)} disabled={importing}>{t("common.cancel")}</Button>
            <Button onClick={() => void submitJSONImport()} disabled={importing || jsonSelected.size === 0}>
              {importing ? <Loader2 className="size-4 animate-spin" /> : <Upload className="size-4" />}
              {importing ? t("traecn.adding") : t("traecn.jsonImportBtn", { count: jsonSelected.size })}
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          {renderJSONImportPanel()}
          <div className="grid gap-3 border-t border-border pt-4 sm:grid-cols-2">
            <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.nameLabel")}</span><Input value={addForm.name} onChange={(event) => setAddForm((form) => ({ ...form, name: event.target.value }))} placeholder={t("traecn.namePlaceholder")} /></label>
            <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.hostLabel")}</span><Input value={addForm.host} onChange={(event) => setAddForm((form) => ({ ...form, host: event.target.value }))} placeholder={DEFAULT_HOST} /></label>
          </div>
          <SchedulerPriorityField value={addForm.schedulerPriority} onChange={(value) => setAddForm((form) => ({ ...form, schedulerPriority: value }))} />
          <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.proxyLabel")}</span><Input value={addForm.proxyURL} onChange={(event) => setAddForm((form) => ({ ...form, proxyURL: event.target.value }))} placeholder="http://127.0.0.1:7890" /></label>
          <div className="space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("accounts.importGroupsLabel")}</span><AccountGroupMultiSelect groups={traeGroups} value={addForm.groupIDs} onChange={(value) => setAddForm((form) => ({ ...form, groupIDs: value }))} placeholder={t("accounts.importGroupsPlaceholder")} emptyLabel={t("accounts.groupsNone")} selectedLabel={t("accounts.groupsSelected", { count: addForm.groupIDs.length })} /></div>
          <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={addForm.enabled} onChange={(event) => setAddForm((form) => ({ ...form, enabled: event.target.checked }))} className="size-4 accent-primary" />{t("traecn.enableOnImport")}</label>
          {addResult ? <ImportResult result={addResult} /> : null}
        </div>
      </Modal>

      <Modal
        show={showResponsesAdd}
        title={t("traecn.addResponsesTitle")}
        contentClassName="sm:max-w-[680px]"
        onClose={() => { if (!responsesAdding) setShowResponsesAdd(false); }}
        footer={
          <>
            <Button variant="outline" onClick={() => setShowResponsesAdd(false)} disabled={responsesAdding}>{t("common.cancel")}</Button>
            <Button onClick={() => void submitResponsesAccount()} disabled={responsesAdding || !responsesForm.api_key.trim() || responsesForm.models.length === 0}>
              {responsesAdding ? <Loader2 className="size-4 animate-spin" /> : <Plus className="size-4" />}
              {responsesAdding ? t("traecn.adding") : t("accounts.addAccount")}
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          <div className="rounded-lg border border-primary/20 bg-primary/5 px-3 py-2 text-xs leading-relaxed text-muted-foreground">
            {t("traecn.addResponsesHint")}
          </div>
          <label className="block space-y-1.5">
            <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiNameLabel")}</span>
            <Input value={responsesForm.name ?? ""} onChange={(event) => setResponsesForm((form) => ({ ...form, name: event.target.value }))} placeholder={t("accounts.openaiNamePlaceholder")} />
          </label>
          <label className="block space-y-1.5">
            <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiBaseUrl")} *</span>
            <Input value={responsesForm.base_url} onChange={(event) => setResponsesForm((form) => ({ ...form, base_url: event.target.value }))} placeholder="https://api.openai.com" />
          </label>
          <label className="block space-y-1.5">
            <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiApiKey")} *</span>
            <Input type="password" value={responsesForm.api_key} onChange={(event) => setResponsesForm((form) => ({ ...form, api_key: event.target.value }))} placeholder="sk-..." />
          </label>
          <label className="block space-y-1.5">
            <span className="text-xs font-semibold text-muted-foreground">{t("traecn.proxyLabel")}</span>
            <Input value={responsesForm.proxy_url} onChange={(event) => setResponsesForm((form) => ({ ...form, proxy_url: event.target.value }))} placeholder="http://127.0.0.1:7890" />
          </label>
          <SchedulerPriorityField value={responsesSchedulerPriorityInput} onChange={setResponsesSchedulerPriorityInput} />
          <div className="space-y-2">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiModels")} *</span>
              <Button type="button" variant="outline" size="sm" onClick={() => void fetchResponsesModels()} disabled={responsesModelsLoading || !responsesForm.api_key.trim()}>
                <RefreshCw className={cn("size-3.5", responsesModelsLoading && "animate-spin")} />
                {responsesModelsLoading ? t("accounts.openaiModelsFetching") : t("accounts.openaiModelsFetch")}
              </Button>
            </div>
            <div className="flex gap-2">
              <Input value={responsesModelDraft} onChange={(event) => setResponsesModelDraft(event.target.value)} onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); addResponsesModels(responsesModelDraft); } }} onPaste={(event) => { const value = event.clipboardData.getData("text"); if (parseLines(value).length > 1) { event.preventDefault(); addResponsesModels(value); } }} placeholder={t("accounts.openaiModelsPlaceholder")} />
              <Button type="button" variant="outline" onClick={() => addResponsesModels(responsesModelDraft)} disabled={!responsesModelDraft.trim()}>{t("accounts.openaiModelsAdd")}</Button>
            </div>
            {responsesForm.models.length > 0 ? (
              <div className="flex flex-wrap gap-1.5">
                {responsesForm.models.map((model) => (
                  <Badge key={model} variant="secondary" className="gap-1">
                    {model}
                    <button type="button" aria-label={`Remove ${model}`} onClick={() => setResponsesForm((form) => ({ ...form, models: form.models.filter((value) => value !== model) }))}><X className="size-3" /></button>
                  </Badge>
                ))}
              </div>
            ) : <p className="text-xs text-muted-foreground">{t("accounts.openaiModelsEmpty")}</p>}
          </div>
          <div className="space-y-1.5">
            <span className="text-xs font-semibold text-muted-foreground">{t("accounts.importGroupsLabel")}</span>
            <AccountGroupMultiSelect groups={traeGroups} value={responsesForm.group_ids ?? []} onChange={(value) => setResponsesForm((form) => ({ ...form, group_ids: value }))} placeholder={t("accounts.importGroupsPlaceholder")} emptyLabel={t("accounts.groupsNone")} selectedLabel={t("accounts.groupsSelected", { count: responsesForm.group_ids?.length ?? 0 })} />
            {traeGroups.length === 0 ? <p className="text-xs text-amber-600">{t("traecn.addResponsesNoGroup")}</p> : null}
          </div>
        </div>
      </Modal>

      <Modal
        show={showAdd}
        title={t("traecn.addTitle")}
        onClose={() => { if (!adding && !oauthBusy) setShowAdd(false); }}
        contentClassName="sm:max-w-[680px]"
        footer={
          <>
            <Button variant="outline" onClick={() => { resetOAuthSession(); setShowAdd(false); }} disabled={adding}>{t("common.cancel")}</Button>
            {addMethod === "rt" ? (
              <Button onClick={() => void submitAdd()} disabled={adding}>
                {adding ? <Loader2 className="size-4 animate-spin" /> : <Plus className="size-4" />}
                {adding ? t("traecn.adding") : t("traecn.submit")}
              </Button>
            ) : addMethod === "json" ? (
              <Button onClick={() => void submitJSONImport()} disabled={adding || jsonSelected.size === 0}>
                {adding ? <Loader2 className="size-4 animate-spin" /> : <Upload className="size-4" />}
                {adding ? t("traecn.adding") : t("traecn.jsonImportBtn", { count: jsonSelected.size })}
              </Button>
            ) : oauthSession ? (
              <Button onClick={() => { resetOAuthSession(); setShowAdd(false); }} disabled={oauthClaiming}>
                {oauthClaiming ? <Loader2 className="size-4 animate-spin" /> : null}
                {oauthClaiming ? t("traecn.oauthClaiming") : t("common.close")}
              </Button>
            ) : (
              <Button onClick={() => void startOAuth()} disabled={oauthBusy}>
                {oauthBusy ? <Loader2 className="size-4 animate-spin" /> : <KeyRound className="size-4" />}
                {oauthBusy ? t("traecn.oauthStarting") : t("traecn.oauthStartBtn")}
              </Button>
            )}
          </>
        }
      >
        <div className="space-y-4">
          {/* 添加方式切换：OAuth 授权 / RT 导入 / JSON 导入 */}
          <div className="grid grid-cols-3 gap-1 rounded-xl border border-border bg-muted/50 p-1">
            <button
              onClick={() => { setAddMethod("oauth"); setAddResult(null); }}
              className={`min-w-0 flex items-center justify-center gap-1.5 rounded-lg px-2 py-2 text-sm font-semibold whitespace-nowrap transition-all ${
                addMethod === "oauth" ? "bg-background shadow-sm text-foreground" : "text-muted-foreground hover:text-foreground"
              }`}
            >
              <KeyRound className="size-3.5" />
              {t("traecn.addMethodOAuth")}
            </button>
            <button
              onClick={() => { setAddMethod("rt"); setAddResult(null); }}
              className={`min-w-0 flex items-center justify-center gap-1.5 rounded-lg px-2 py-2 text-sm font-semibold whitespace-nowrap transition-all ${
                addMethod === "rt" ? "bg-background shadow-sm text-foreground" : "text-muted-foreground hover:text-foreground"
              }`}
            >
              <RefreshCw className="size-3.5" />
              {t("traecn.addMethodRT")}
            </button>
            <button
              onClick={() => { setAddMethod("json"); setAddResult(null); }}
              className={`min-w-0 flex items-center justify-center gap-1.5 rounded-lg px-2 py-2 text-sm font-semibold whitespace-nowrap transition-all ${
                addMethod === "json" ? "bg-background shadow-sm text-foreground" : "text-muted-foreground hover:text-foreground"
              }`}
            >
              <FileJson className="size-3.5" />
              {t("traecn.addMethodJSON")}
            </button>
          </div>

          {addMethod === "oauth" ? (
            <div className="space-y-3">
              <div className="rounded-lg border border-primary/20 bg-primary/5 px-3 py-2 text-xs leading-relaxed text-muted-foreground">{t("traecn.oauthHint")}</div>
              {oauthSession ? (
                <div className="space-y-3">
                  <div className="space-y-1.5">
                    <span className="text-xs font-semibold text-muted-foreground">{t("traecn.oauthLinkLabel")}</span>
                    <div className="flex items-center gap-2">
                      <input
                        readOnly
                        value={oauthSession.verification_uri ?? ""}
                        className="min-w-0 flex-1 truncate rounded-md border border-input bg-muted/40 px-3 py-2 font-mono text-xs"
                      />
                      <Button variant="outline" size="sm" className="shrink-0" onClick={() => void handleCopy(oauthSession.verification_uri ?? "")}>
                        <Copy className="size-3.5" />
                        {t("traecn.oauthCopyLink")}
                      </Button>
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-xs">
                    <Badge variant={oauthSession.state === "ready" ? "default" : oauthSession.state === "error" || oauthSession.state === "expired" ? "destructive" : "secondary"}>
                      {t(`traecn.oauthState_${oauthSession.state}`)}
                    </Badge>
                    {oauthSession.state === "pending" && oauthSession.expires_in > 0 ? (
                      <span className="text-muted-foreground">{t("traecn.oauthExpiresIn", { seconds: oauthSession.expires_in })}</span>
                    ) : null}
                    {oauthSession.state === "pending" ? <Loader2 className="size-3.5 animate-spin text-muted-foreground" /> : null}
                    {oauthSession.message ? <span className="text-muted-foreground">{oauthSession.message}</span> : null}
                  </div>
                  <div className="space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2">
                    <span className="text-xs font-semibold text-foreground">{t("traecn.oauthPasteTitle")}</span>
                    <p className="text-[11px] leading-relaxed text-muted-foreground">{t("traecn.oauthPasteHint")}</p>
                    <div className="flex items-center gap-2">
                      <Input
                        value={oauthCallbackInput}
                        onChange={(event) => setOauthCallbackInput(event.target.value)}
                        placeholder={t("traecn.oauthCallbackPlaceholder")}
                        className="font-mono text-xs"
                      />
                      <Button variant="outline" size="sm" onClick={() => void completeOAuthManually()} disabled={oauthBusy || !oauthCallbackInput.trim()}>
                        {oauthBusy ? <Loader2 className="size-3.5 animate-spin" /> : null}
                        {t("traecn.oauthSubmitCallback")}
                      </Button>
                    </div>
                  </div>
                  <div className="space-y-1 rounded-lg border border-border bg-muted/25 px-3 py-2">
                    <span className="text-xs font-semibold text-muted-foreground">{t("traecn.oauthCallbackLabel")}</span>
                    <p className="break-all font-mono text-[11px] text-muted-foreground">{oauthSession.callback_url}</p>
                    <p className="text-[11px] leading-relaxed text-muted-foreground">{t("traecn.oauthCallbackHint")}</p>
                  </div>
                </div>
              ) : (
                <div className="rounded-lg border border-border bg-muted/25 px-3 py-6 text-center text-xs text-muted-foreground">
                  {t("traecn.oauthIdleHint")}
                </div>
              )}
            </div>
          ) : null}

          {addMethod === "rt" ? (
            <div className="space-y-4">
              <div className="rounded-lg border border-primary/20 bg-primary/5 px-3 py-2 text-xs leading-relaxed text-muted-foreground">{t("traecn.refreshTokenHint")}</div>
              <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.refreshTokensLabel")} *</span><textarea value={addForm.refreshTokens} onChange={(event) => setAddForm((form) => ({ ...form, refreshTokens: event.target.value }))} placeholder={t("traecn.refreshTokensPlaceholder")} className="min-h-36 w-full resize-y rounded-md border border-input bg-transparent px-3 py-2 font-mono text-xs outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50" /></label>
            </div>
          ) : null}

          {addMethod === "json" ? renderJSONImportPanel() : null}

          {/* 三种方式共用的账号元数据 */}
          <div className="grid gap-3 border-t border-border pt-4 sm:grid-cols-2">
            <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.nameLabel")}</span><Input value={addForm.name} onChange={(event) => setAddForm((form) => ({ ...form, name: event.target.value }))} placeholder={t("traecn.namePlaceholder")} /></label>
            <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.hostLabel")}</span><Input value={addForm.host} onChange={(event) => setAddForm((form) => ({ ...form, host: event.target.value }))} placeholder={DEFAULT_HOST} /></label>
          </div>
          <SchedulerPriorityField value={addForm.schedulerPriority} onChange={(value) => setAddForm((form) => ({ ...form, schedulerPriority: value }))} />
          <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.proxyLabel")}</span><Input value={addForm.proxyURL} onChange={(event) => setAddForm((form) => ({ ...form, proxyURL: event.target.value }))} placeholder="http://127.0.0.1:7890" /></label>
          <div className="rounded-lg border border-border bg-muted/25 px-3 py-2 text-xs leading-relaxed text-muted-foreground">{t("traecn.modelsFromUpstreamHint")}</div>
          <div className="space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("accounts.importGroupsLabel")}</span><AccountGroupMultiSelect groups={traeGroups} value={addForm.groupIDs} onChange={(value) => setAddForm((form) => ({ ...form, groupIDs: value }))} placeholder={t("accounts.importGroupsPlaceholder")} emptyLabel={t("accounts.groupsNone")} selectedLabel={t("accounts.groupsSelected", { count: addForm.groupIDs.length })} /></div>
          <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={addForm.enabled} onChange={(event) => setAddForm((form) => ({ ...form, enabled: event.target.checked }))} className="size-4 accent-primary" />{t("traecn.enableOnImport")}</label>
          {addResult ? <ImportResult result={addResult} /> : null}
        </div>
      </Modal>

      <Modal show={Boolean(editing)} title={t("traecn.editTitle")} onClose={() => { if (!saving) setEditing(null); }} contentClassName={editing?.openai_responses_api ? "sm:max-w-[680px]" : "sm:max-w-[560px]"} footer={<><Button variant="outline" onClick={() => setEditing(null)} disabled={saving}>{t("common.cancel")}</Button><Button onClick={() => void submitEdit()} disabled={saving}>{saving ? <Loader2 className="size-4 animate-spin" /> : null}{saving ? t("common.saving") : t("common.save")}</Button></>}>
        <div className="space-y-4">
          {editing?.openai_responses_api ? (
            <>
              <label className="block space-y-1.5">
                <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiNameLabel")}</span>
                <Input value={responsesEditForm.name ?? ""} onChange={(event) => setResponsesEditForm((form) => ({ ...form, name: event.target.value }))} placeholder={t("accounts.openaiNamePlaceholder")} />
              </label>
              <label className="block space-y-1.5">
                <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiBaseUrl")} *</span>
                <Input value={responsesEditForm.base_url} onChange={(event) => setResponsesEditForm((form) => ({ ...form, base_url: event.target.value }))} placeholder="https://api.openai.com" />
              </label>
              <label className="block space-y-1.5">
                <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiApiKey")}</span>
                <Input type="password" value={responsesEditForm.api_key ?? ""} onChange={(event) => setResponsesEditForm((form) => ({ ...form, api_key: event.target.value }))} placeholder={t("accounts.openaiApiKeyKeepPlaceholder")} />
              </label>
              <label className="block space-y-1.5">
                <span className="text-xs font-semibold text-muted-foreground">{t("traecn.proxyLabel")}</span>
                <Input value={responsesEditForm.proxy_url} onChange={(event) => setResponsesEditForm((form) => ({ ...form, proxy_url: event.target.value }))} placeholder="http://127.0.0.1:7890" />
              </label>
              <SchedulerPriorityField value={responsesEditPriorityInput} onChange={setResponsesEditPriorityInput} />
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-semibold text-muted-foreground">{t("accounts.openaiModels")} *</span>
                  <Button type="button" variant="outline" size="sm" onClick={() => void fetchResponsesEditModels()} disabled={responsesEditModelsLoading}>
                    <RefreshCw className={cn("size-3.5", responsesEditModelsLoading && "animate-spin")} />
                    {responsesEditModelsLoading ? t("accounts.openaiModelsFetching") : t("accounts.openaiModelsFetch")}
                  </Button>
                </div>
                <div className="flex gap-2">
                  <Input value={responsesEditModelDraft} onChange={(event) => setResponsesEditModelDraft(event.target.value)} onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); addResponsesEditModels(responsesEditModelDraft); } }} onPaste={(event) => { const value = event.clipboardData.getData("text"); if (parseLines(value).length > 1) { event.preventDefault(); addResponsesEditModels(value); } }} placeholder={t("accounts.openaiModelsPlaceholder")} />
                  <Button type="button" variant="outline" onClick={() => addResponsesEditModels(responsesEditModelDraft)} disabled={!responsesEditModelDraft.trim()}>{t("accounts.openaiModelsAdd")}</Button>
                </div>
                {responsesEditForm.models.length > 0 ? (
                  <div className="flex flex-wrap gap-1.5">
                    {responsesEditForm.models.map((model) => (
                      <Badge key={model} variant="secondary" className="gap-1">
                        {model}
                        <button type="button" aria-label={`Remove ${model}`} onClick={() => setResponsesEditForm((form) => ({ ...form, models: form.models.filter((value) => value !== model) }))}><X className="size-3" /></button>
                      </Badge>
                    ))}
                  </div>
                ) : <p className="text-xs text-muted-foreground">{t("accounts.openaiModelsEmpty")}</p>}
              </div>
              <div className="space-y-1.5">
                <span className="text-xs font-semibold text-muted-foreground">{t("accounts.groupsLabel")}</span>
                <AccountGroupMultiSelect groups={traeGroups} value={responsesEditForm.group_ids ?? []} onChange={(value) => setResponsesEditForm((form) => ({ ...form, group_ids: value }))} placeholder={t("accounts.groupsPlaceholder")} emptyLabel={t("accounts.groupsNone")} selectedLabel={t("accounts.groupsSelected", { count: responsesEditForm.group_ids?.length ?? 0 })} />
              </div>
            </>
          ) : (
            <>
              <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.nameLabel")}</span><Input value={editForm.name} onChange={(event) => setEditForm((form) => ({ ...form, name: event.target.value }))} /></label>
              <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.hostLabel")}</span><Input value={editForm.host} onChange={(event) => setEditForm((form) => ({ ...form, host: event.target.value }))} /></label>
              <label className="block space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("traecn.proxyLabel")}</span><Input value={editForm.proxyURL} onChange={(event) => setEditForm((form) => ({ ...form, proxyURL: event.target.value }))} /></label>
              <div className="space-y-1.5">
                <span className="text-xs font-semibold text-muted-foreground">{t("traecn.creditsPoolLabel")}</span>
                <Select
                  value={editForm.creditsPool}
                  options={[
                    { value: "auto", label: t("traecn.creditsPoolAuto") },
                    { value: "code", label: t("traecn.creditsPoolCodeOnly") },
                    { value: "work", label: t("traecn.creditsPoolWorkOnly") },
                  ]}
                  onValueChange={(value) => setEditForm((form) => ({ ...form, creditsPool: value as TraeCNCreditsPoolMode }))}
                />
                <span className="block text-[11px] text-muted-foreground">{t("traecn.creditsPoolHint")}</span>
              </div>
              <SchedulerPriorityField value={editForm.schedulerPriority} onChange={(value) => setEditForm((form) => ({ ...form, schedulerPriority: value }))} />
              <div className="rounded-lg border border-border bg-muted/25 px-3 py-2 text-xs leading-relaxed text-muted-foreground">{t("traecn.modelsFromUpstreamHint")}</div>
              <div className="space-y-1.5"><span className="text-xs font-semibold text-muted-foreground">{t("accounts.groupsLabel")}</span><AccountGroupMultiSelect groups={traeGroups} value={editForm.groupIDs} onChange={(value) => setEditForm((form) => ({ ...form, groupIDs: value }))} placeholder={t("accounts.groupsPlaceholder")} emptyLabel={t("accounts.groupsNone")} selectedLabel={t("accounts.groupsSelected", { count: editForm.groupIDs.length })} /></div>
            </>
          )}
        </div>
      </Modal>
      {testingAccount ? (
        <TraeCNTestConnectionModal
          account={testingAccount}
          availableModels={testingAccount.models?.length ? testingAccount.models : models}
          preferredModel={traecnTestModel}
          onSettled={() => void reload(true)}
          onClose={() => setTestingAccount(null)}
        />
      ) : null}
      <TraeCNModelsModal account={modelsAccount} catalog={models} onClose={() => setModelsAccount(null)} />
      {usageAccount && <AccountUsageModal account={usageAccount} onClose={() => setUsageAccount(null)} showCreditSettings={false} officialUsage={false} />}
      {showConversion && <TraeCNModelUsageModal catalog={models} onClose={() => setShowConversion(false)} />}
      {confirmDialog}
    </div>
  );
}
