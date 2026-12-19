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
import { Button, Field, api, date, run, type Prefs } from "./common";

const modes = {
  Ask: { auto: "使用默认命名", ask: "有说明时询问" },
  Group: { on: "每组独立目录", off: "平铺保存" },
  File: { original: "原名优先", caption: "说明优先", source: "来源编号" },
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
type Account = { Status: string; Checked: number; Bound: boolean };

export function XAccount({ id, proxy }: { id: number; proxy: string }) {
  const route = "/users/" + id + "/x";
  const { data, refetch, error } = useQuery({
    queryKey: ["x-account", id],
    queryFn: () => api<Account>(route),
  });
  const [busy, set] = useState("");
  async function update(kind: string, file?: File) {
    if (busy) return;
    if (
      kind === "delete" &&
      !confirm("解绑后正在使用此凭证的下载将中止，确认解绑？")
    )
      return;
    set(kind);
    try {
      await run(
        async () => {
          if (kind === "verify") await api(route + "/verify", {});
          else if (kind === "delete") await api(route, undefined, "DELETE");
          else if (file) await api(route, file, "PUT");
          await refetch();
        },
        kind === "verify"
          ? ""
          : kind === "delete"
            ? "已解除绑定"
            : "已导入，请验证登录状态",
      );
    } finally {
      set("");
    }
  }
  return (
    <div className="space-y-4">
      <div className="row">
        <h2>
          <ShieldCheck />X 登录状态
        </h2>
        <span
          className={"pill " + (data?.Status === "已验证" ? "completed" : "")}
        >
          {data?.Status || error?.message || "读取中"}
        </span>
      </div>
      <div className="p-4 bg-muted rounded-xl space-y-1">
        <b>Telegram ID · {id}</b>
        <small>系统网络 · {proxy ? "SOCKS5 · " + proxy : "直连"}</small>
        {proxy && <ProxyTest />}
        <small>
          最近验证 · {data?.Checked ? date(data.Checked) : "暂无记录"}
        </small>
        <p className="mt-3">
          仅在公开访问明确要求登录时使用此用户的 X
          账号。媒体保存到当前选择的目录，共享该目录的人也能看到。
        </p>
      </div>
      <p>
        导入该用户授权的 Netscape 格式 cookies.txt。只保存 X 的 auth_token 和
        ct0，文件上限 1 MB。请通过 HTTPS 或本机访问上传。
      </p>
      <div className="flex flex-wrap gap-2">
        <Button asChild className={busy ? "opacity-50" : ""}>
          <label>
            <Upload />
            {data?.Bound ? "更新 Cookies" : "导入 Cookies"}
            <input
              type="file"
              hidden
              accept=".txt,text/plain"
              disabled={!!busy}
              onChange={(e) => {
                const file = e.target.files?.[0];
                e.target.value = "";
                if (file) update("upload", file);
              }}
            />
          </label>
        </Button>
        <Button
          disabled={!data?.Bound || !!busy}
          variant="outline"
          onClick={() => update("verify")}
        >
          <RefreshCw className={busy === "verify" ? "animate-spin" : ""} />
          {busy === "verify" ? "验证中" : "验证登录"}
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
