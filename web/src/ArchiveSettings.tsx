import { ProxyTest } from "./StorageEditor";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  FolderTree,
  ShieldCheck,
  Upload,
  Unlink,
  RefreshCw,
} from "lucide-react";
import { Button, Field, api, client, date, run, type Prefs } from "./common";

const modes = {
  Ask: { auto: "使用默认命名", ask: "有说明时询问" },
  Group: { on: "每组独立目录", off: "平铺保存" },
  File: { original: "原名优先", sequence: "任务编号 + 原名", caption: "说明优先", source: "来源编号" },
  Folder: { caption: "说明优先", date: "日期加说明", source: "来源编号" },
};
const names = {
  Ask: "下载前",
  Group: "分组保存",
  File: "文件命名",
  Folder: "目录命名",
};
export function ArchiveSettings({
  prefs,
  defaults,
}: {
  prefs: Prefs;
  defaults?: Prefs;
}) {
  return (
    <div className="space-y-4">
      <h2>
        <FolderTree />
        {defaults ? "个人归档偏好" : "默认归档规则"}
      </h2>
      <div
        className={
          defaults ? "grid gap-3 sm:grid-cols-2" : "grid gap-4 md:grid-cols-4"
        }
      >
        {(["Group", "File", "Folder", "Ask"] as const).map((k) => {
          const values: Record<string, string> = modes[k];
          return (
            <Field key={k} label={names[k]}>
              <select name={"pref" + k} defaultValue={prefs?.[k] || ""}>
                {defaults && (
                  <option value="">继承 · {values[defaults[k]]}</option>
                )}
                {Object.entries(values).map(([value, text]) => (
                  <option key={value} value={value}>
                    {text}
                  </option>
                ))}
              </select>
            </Field>
          );
        })}
      </div>
      <small>
        仅对新任务生效。单文件直接保存，说明使用 Telegram 附文或 X
        正文的首个有效行。无说明时自动回退。
        任务编号按提交顺序排列，例如 000056_旅行.mp4，同组文件加序号，如 000057-01_日落.jpg。
      </small>
    </div>
  );
}
export function readPrefs(data: FormData): Prefs {
  return {
    Ask: String(data.get("prefAsk") || ""),
    Group: String(data.get("prefGroup") || ""),
    File: String(data.get("prefFile") || ""),
    Folder: String(data.get("prefFolder") || ""),
  };
}
type Account = {
  Status: string;
  Checked: number;
  Bound: boolean;
  Username?: string;
  Detail?: string;
};

// 在浏览器内筛选登录字段，复用原有文件接口和服务端校验。
function cookieFile(input: string) {
  const values = new Map<string, string>();
  for (const part of input
    .trim()
    .replace(/^cookie:\s*/i, "")
    .split(";")) {
    const item = part.trim();
    const index = item.indexOf("=");
    if (index < 0) continue;
    const key = item.slice(0, index).trim();
    if (key !== "auth_token" && key !== "ct0") continue;
    const value = item.slice(index + 1).trim();
    if (!value || /\s/.test(value)) throw Error(key + " 格式无效");
    if (values.has(key) && values.get(key) !== value)
      throw Error("存在多份不同的登录信息，请只粘贴一个账号的 Cookie");
    values.set(key, value);
  }
  const missing = ["auth_token", "ct0"].filter((key) => !values.has(key));
  if (missing.length) throw Error("Cookie 缺少 " + missing.join(" 和 "));
  const lines = Array.from(
    values,
    ([key, value]) => `.x.com\tTRUE\t/\tTRUE\t0\t${key}\t${value}\n`,
  );
  return new File(lines, "cookies.txt", { type: "text/plain" });
}

export function XAccount({ id, proxy }: { id: number; proxy: string }) {
  const route = "/users/" + id + "/x";
  const queryKey = ["x-account", id];
  const { data, error } = useQuery({
    queryKey,
    queryFn: () => api<Account>(route),
  });
  const [busy, setBusy] = useState("");
  const [paste, setPaste] = useState(true);
  const [input, setInput] = useState("");
  const [file, setFile] = useState<File>();
  async function update(kind: "save" | "verify" | "delete") {
    if (busy) return;
    if (
      kind === "delete" &&
      !confirm("解绑后正在使用此凭证的下载将中止，确认解绑？")
    )
      return;
    setBusy(kind);
    try {
      await run(
        async () => {
          await client.cancelQueries({ queryKey });
          if (kind === "delete") {
            client.setQueryData(
              queryKey,
              await api<Account>(route, undefined, "DELETE"),
            );
            return;
          }
          if (kind === "save") {
            const body = paste ? cookieFile(input) : file;
            if (!body || !body.size || body.size > 1024 * 1024)
              throw Error("请选择非空且不超过 1 MB 的文件");
            client.setQueryData(
              queryKey,
              await api<Account>(route, body, "PUT"),
            );
            setInput("");
            setFile(undefined);
            setBusy("verify");
          }
          client.setQueryData(
            queryKey,
            await api<Account>(route + "/verify", {}),
          );
        },
        kind === "delete" ? "已解除绑定" : "",
      );
    } finally {
      setBusy("");
    }
  }
  return (
    <div className="space-y-4">
      <div className="row" aria-live="polite">
        <h2>
          <ShieldCheck />X 登录状态
        </h2>
        <span
          className={"pill " + (data?.Status === "已验证" ? "completed" : "")}
        >
          {data?.Status || error?.message || "读取中"}
          {data?.Username && " · @" + data.Username}
        </span>
      </div>
      {data?.Detail && <p role="status">{data.Detail}</p>}
      <div className="p-4 bg-muted rounded-xl space-y-1">
        <b>Telegram ID · {id}</b>
        <small>系统网络 · {proxy.startsWith("Xray · ") ? proxy : proxy ? "SOCKS5 · " + proxy : "直连"}</small>
        {proxy && <ProxyTest />}
        <small>
          最近验证 · {data?.Checked ? date(data.Checked) : "暂无记录"}
        </small>
        <p className="mt-3">
          公开访问不可用时，默认在 Telegram 询问本人是否使用 X 账号，可在 /settings 修改。共享保存目录的人也能看到媒体。
        </p>
      </div>
      <div className="flex gap-2">
        {["粘贴 Cookie", "导入文件"].map((label, i) => (
          <Button
            key={label}
            variant={paste === (i === 0) ? "secondary" : "ghost"}
            aria-pressed={paste === (i === 0)}
            disabled={!!busy}
            onClick={() => setPaste(i === 0)}
          >
            {label}
          </Button>
        ))}
      </div>
      {paste ? (
        <>
          <textarea
            className="w-full rounded-lg border p-3 text-sm resize-y"
            aria-label="X Cookie"
            rows={3}
            autoComplete="off"
            spellCheck={false}
            placeholder="在此粘贴 X 网站的 Cookie"
            value={input}
            disabled={!!busy}
            onChange={(e) => setInput(e.target.value)}
          />
          <details>
            <summary className="cursor-pointer text-primary">
              如何获取 Cookie？
            </summary>
            <ol className="list-decimal pl-5 mt-2 space-y-1">
              <li>用 Chrome 或 Edge 登录本人的 x.com 账号。</li>
              <li>
                按 F12 打开开发者工具，选择「网络」（Network），刷新页面。
              </li>
              <li>
                选择域名为 x.com 的页面请求，在「标头 → 请求标头」找到 Cookie。
              </li>
              <li>复制该字段的值，粘贴到上方。请勿分享登录信息。</li>
            </ol>
          </details>
        </>
      ) : (
        <div>
          <Button asChild variant="outline" disabled={!!busy}>
            <label>
              <Upload />
              选择 cookies.txt
              <input
                type="file"
                hidden
                accept=".txt,text/plain"
                disabled={!!busy}
                onChange={(e) => {
                  setFile(e.target.files?.[0]);
                  e.target.value = "";
                }}
              />
            </label>
          </Button>
          <small className="break-all">
            {file?.name || "Netscape 格式，最大 1 MB"}
          </small>
        </div>
      )}
      <small>仅保存 auth_token 和 ct0。请通过 HTTPS 或本机访问。</small>
      <div className="flex flex-wrap gap-2">
        <Button
          disabled={!!busy || !(paste ? input.trim() : file)}
          onClick={() => update("save")}
        >
          {busy === "save" ? "保存中…" : "保存并验证"}
        </Button>
        <Button
          disabled={!data?.Bound || !!busy}
          variant="outline"
          onClick={() => update("verify")}
        >
          <RefreshCw className={busy === "verify" ? "animate-spin" : ""} />
          {busy === "verify" ? "验证中…" : "重新验证"}
        </Button>
        <Button
          disabled={!data?.Bound || !!busy}
          variant="ghost"
          onClick={() => update("delete")}
        >
          <Unlink />
          解除绑定
        </Button>
      </div>
    </div>
  );
}
