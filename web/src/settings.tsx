import { StorageEditor, kinds } from "./StorageEditor";
import { NetworkExit } from "./NetworkExit";
import { ArchiveSettings, readPrefs, XAccount } from "./ArchiveSettings";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Eye,
  EyeOff,
  Pencil,
  Trash2,
  Plus,
  FolderOpen,
  UserRound,
  Check,
  Settings2,
  ShieldCheck,
  Send,
  RefreshCw,
} from "lucide-react";
import {
  api,
  client,
  run,
  Button,
  Card,
  Field,
  Head,
  Empty,
  Input,
  Modal,
  date,
  type State,
  type Config,
  type User,
} from "./common";
async function save(cfg: Config) {
  return run(async () => {
    await api("/settings", cfg, "PUT");
    await client.invalidateQueries({ queryKey: ["state"] });
  }, "配置已保存");
}
export function Access({ s, users }: { s: State; users: boolean }) {
  const c = s.config;
  const [account, setAccount] = useState<number>();
  const [edit, set] = useState<{ index: number; config: Config }>();
  const name = users ? "用户" : "存储目录";
  function open(i: number) {
    set({ index: i, config: structuredClone(c) });
  }
  async function remove(i: number) {
    if (!confirm("确认移除该" + name + "？磁盘上的文件将保留。")) return;
    if (!users) {
      await run(async () => {
        await api(
          "/storages/" + c.Stores[i].ID,
          { Version: c.Version },
          "DELETE",
        );
        await client.invalidateQueries({ queryKey: ["state"] });
      });
      return;
    }
    const cfg = structuredClone(c);
    cfg.Users.splice(i, 1);
    await save(cfg);
  }
  const buttons = (i: number) => (
    <div className="flex items-center gap-1">
      <Button
        variant="ghost"
        size="icon"
        aria-label="编辑"
        onClick={() => open(i)}
      >
        <Pencil />
      </Button>
      <Button
        size="icon"
        variant="ghost"
        aria-label="移除"
        onClick={() => remove(i)}
      >
        <Trash2 />
      </Button>
    </div>
  );
  return (
    <>
      <Head
        title={users ? "用户管理" : "存储管理"}
        note={
          users
            ? "只有白名单中的 Telegram 用户可以提交任务。"
            : "添加本地目录、SMB、WebDAV 或 FTP，保存前自动验证连接和文件操作。"
        }
      >
        <Button onClick={() => open(-1)} disabled={users && !c.Stores.length}>
          <Plus />
          添加{name}
        </Button>
      </Head>
      {users ? (
        <Card>
          {!c.Users.length ? (
            <Empty
              text={c.Stores.length ? "还没有授权用户" : "请先添加存储目录"}
            />
          ) : (
            <div className="scroll">
              <table>
                <thead>
                  <tr>
                    <th>用户</th>
                    <th>Telegram ID</th>
                    <th>授权目录</th>
                    <th>默认目录</th>
                    <th>X 登录</th>
                    <th>操作</th>
                  </tr>
                </thead>
                <tbody>
                  {c.Users.map((u, i) => (
                    <tr key={u.ID}>
                      <td>
                        <div className="flex items-center gap-2">
                          <span className="square">
                            <UserRound />
                          </span>
                          {u.Name || "未命名"}
                        </div>
                      </td>
                      <td>{u.ID}</td>
                      <td>{u.Allowed.join("、")}</td>
                      <td>{u.Default}</td>
                      <td>
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() => setAccount(u.ID)}
                        >
                          X 账号
                        </Button>
                      </td>
                      <td>{buttons(i)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      ) : c.Stores.length ? (
        <div className="grid md:grid-cols-2 xl:grid-cols-3 min-[1800px]:grid-cols-4 min-[2300px]:grid-cols-5 gap-5">
          {c.Stores.map((d, i) => (
            <Card key={d.Name} className="p-5">
              <div className="row">
                <span className="square">
                  <FolderOpen />
                </span>
                {buttons(i)}
              </div>
              <div className="row mt-5">
                <h2>{d.Name}</h2>
                {d.Type !== "local" && <small>{s.storageStatus[d.ID]}</small>}
              </div>
              <p className="break-all text-muted-foreground mt-2">
                {d.Type === "local"
                  ? "/" + (d.Path === "." ? "" : d.Path)
                  : [
                      d.URL || d.Host + ":" + d.Port,
                      d.Share,
                      d.Root !== "." ? d.Root : "",
                    ]
                      .filter(Boolean)
                      .join("/")}
              </p>
              <div className="row mt-5 pt-4 border-t text-xs text-muted-foreground">
                {kinds[d.Type]}
                <span>
                  {c.Users.filter((u) => u.Allowed.includes(d.Name)).length}{" "}
                  位用户
                </span>
              </div>
            </Card>
          ))}
        </div>
      ) : (
        <Card>
          <Empty text="还没有设置存储目录" />
        </Card>
      )}
      {account && (
        <Modal title="管理 X 账号" close={() => setAccount(undefined)}>
          <XAccount id={account} proxy={s.proxyHost} />
        </Modal>
      )}
      {edit && (
        <Modal
          title={(edit.index === -1 ? "添加" : "编辑") + name}
          close={() => set(undefined)}
        >
          <Editor
            users={users}
            cfg={edit.config}
            i={edit.index}
            close={() => set(undefined)}
          />
        </Modal>
      )}
    </>
  );
}
function Editor({
  users,
  cfg,
  i,
  close,
}: {
  users: boolean;
  cfg: Config;
  i: number;
  close: () => void;
}) {
  const user = cfg.Users[i];
  const [allowed, set] = useState<string[]>(user?.Allowed || []);
  if (!users)
    return (
      <StorageEditor
        store={cfg.Stores[i]}
        close={close}
        version={cfg.Version}
      />
    );
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        const form = new FormData(e.currentTarget);
        const d = Object.fromEntries(form) as Record<string, string>;
        const next = structuredClone(cfg);
        {
          const u: User = {
            Prefs: readPrefs(form),
            ID: Number(d.ID),
            Name: d.Name.trim(),
            Allowed: allowed,
            Default: d.Default,
          };
          next.Users[i === -1 ? next.Users.length : i] = u;
        }
        if (await save(next)) close();
      }}
    >
      <Field label="用户备注">
        <Input
          name="Name"
          defaultValue={user?.Name}
          placeholder="我的 Telegram"
        />
      </Field>
      {users && (
        <>
          <Field label="Telegram 数字 ID">
            <Input
              required
              name="ID"
              readOnly={!!user}
              pattern="[0-9]+"
              defaultValue={user?.ID}
              placeholder="向机器人发送 /start 获取"
            />
          </Field>
          <fieldset>
            <legend>授权目录</legend>
            <div className="flex flex-wrap gap-4 mt-3">
              {cfg.Stores.map((s) => (
                <label key={s.Name}>
                  <input
                    type="checkbox"
                    checked={allowed.includes(s.Name)}
                    onChange={(e) =>
                      set(
                        e.target.checked
                          ? [...allowed, s.Name]
                          : allowed.filter((n) => n !== s.Name),
                      )
                    }
                  />{" "}
                  {s.Name}
                </label>
              ))}
            </div>
          </fieldset>
          <Field label="默认目录">
            <select required name="Default" defaultValue={user?.Default}>
              {allowed.map((n) => (
                <option key={n}>{n}</option>
              ))}
            </select>
          </Field>
          <ArchiveSettings
            prefs={user?.Prefs || { Group: "", File: "", Folder: "", Ask: "" }}
            defaults={cfg.Defaults}
          />
        </>
      )}
      <Button disabled={!allowed.length}>
        <Check />
        保存授权
      </Button>
    </form>
  );
}
function SecretField({
  name,
  label,
  value,
  placeholder,
}: {
  name: "Hash" | "Token";
  label: string;
  value: string;
  placeholder: string;
}) {
  const [visible, setVisible] = useState(false);
  const action = (visible ? "隐藏 " : "显示 ") + label;
  return (
    <div className="field">
      <label htmlFor={name}>{label}</label>
      <div className="relative">
        <Input
          id={name}
          name={name}
          type={visible ? "text" : "password"}
          className="pr-11"
          defaultValue={value}
          autoComplete="new-password"
          spellCheck={false}
          placeholder={placeholder}
        />
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="absolute right-0 top-0"
          aria-label={action}
          title={action}
          onClick={() => setVisible(!visible)}
        >
          {visible ? <EyeOff /> : <Eye />}
        </Button>
      </div>
    </div>
  );
}

const webFlags = [
  ["Enabled", "启用网页解析"],
  ["Dynamic", "轻量解析无结果时启动 Chromium"],
  ["Manual", "允许手动深度解析"],
  ["Auto", "单个媒体自动下载"],
  ["Preview", "按需生成截图"],
  ["Video", "视频"],
  ["Audio", "音频"],
  ["Images", "图片"],
] as const;
const webLimits = [
  ["LightSeconds", "轻量解析超时（秒）", 5, 180],
  ["BrowserSeconds", "深度解析超时（秒）", 5, 180],
  ["Browsers", "浏览器最大并发", 1, 4],
  ["Limit", "每页候选媒体上限", 1, 200],
  ["Hours", "等待选择（小时）", 1, 168],
  ["Height", "默认画质上限（P，0 为最高）", 0, 8640],
] as const;

export function Settings({ s }: { s: State }) {
  const settings = useQuery({
    queryKey: ["settings", s.config.Version],
    queryFn: () => api<Config>("/settings"),
    gcTime: 0,
    staleTime: Infinity,
  });
  const { data: tools, refetch } = useQuery({
    queryKey: ["tools"],
    queryFn: () => api<Record<string, boolean>>("/tools"),
  });
  const c = settings.data;
  if (!c)
    return settings.error ? (
      <Button onClick={() => settings.refetch()}>读取设置失败，点击重试</Button>
    ) : (
      <p>正在读取设置…</p>
    );
  return (
    <>
      <Head title="系统设置" note="管理 Telegram 连接与下载策略。" />
      <form
        key={c.Version}
        onSubmit={(e) => {
          e.preventDefault();
          const data = new FormData(e.currentTarget);
          const next = { ...c, Web: { ...c.Web }, Defaults: readPrefs(data) };
          for (const [key] of webFlags) next.Web[key] = data.has("web" + key);
          for (const [key] of webLimits) next.Web[key] = Number(data.get("web" + key));
          for (const k of [
            "Parallel",
            "PerUser",
            "Interval",
            "XTitleMaxLength",
            "ReserveMB",
            "RetryCount",
            "RetryInterval",
            "APIID",
          ] as const)
            next[k] = Number(data.get(k));
          for (const k of ["Hash", "Token", "Proxy"] as const)
            next[k] = String(data.get(k)).trim();
          const exit = String(data.get("Exit"));
          next.Exit = exit === "direct" || exit === "socks5" ? exit : "xray";
          next.NodeID = next.Exit === "xray" ? exit : "";
          next.ProxyDNS = { Enabled: data.has("proxyDNS"), URL: String(data.get("dohURL")).trim() };
          next.ChinaBypass = {
            Enabled: data.has("chinaBypass"),
            URLs: String(data.get("ruleURLs")).split(/\r?\n/).map((line) => line.trim()).filter(Boolean),
            DownloadExit: data.get("ruleExit") === "direct" ? "direct" : "xray",
            AutoUpdate: data.has("ruleAuto"),
            IntervalHours: Number(data.get("ruleHours")),
          };
          save(next);
        }}
      >
        <Card className="p-6 space-y-5">
          <div className="row">
            <h2>
              <Send />
              Telegram 连接
            </h2>
            <span className="pill">{s.status}</span>
          </div>
          <div className="grid gap-4 md:grid-cols-3">
            <Field label="API ID">
              <Input
                type="number"
                name="APIID"
                min={1}
                defaultValue={c.APIID || ""}
              />
            </Field>
            <SecretField
              name="Hash"
              label="API Hash"
              value={c.Hash}
              placeholder="来自 my.telegram.org"
            />
            <SecretField
              name="Token"
              label="Bot Token"
              value={c.Token}
              placeholder="来自 @BotFather"
            />
          </div>
          <small>
            保存后自动连接。API ID 和 API Hash 来自
            my.telegram.org，机器人令牌由 @BotFather 创建。
          </small>
        </Card>
        <NetworkExit config={c} />
        <Card className="p-6">
          <ArchiveSettings prefs={c.Defaults} />
        </Card>
        <Card className="p-6 space-y-5">
          <h2><Settings2 />网页媒体解析</h2>
          <small>默认先检查直链、页面内容和 yt-dlp 结果。关闭 Chromium 后只使用轻量解析，手动深度解析也会停用。</small>
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
            {webFlags.map(([key, label]) => (
              <label key={key}>
                <input type="checkbox" name={"web" + key} defaultChecked={c.Web[key]} /> {label}
              </label>
            ))}
          </div>
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
            {webLimits.map(([key, label, min, max]) => (
              <Field key={key} label={label}>
                <Input type="number" name={"web" + key} min={min} max={max} defaultValue={c.Web[key]} required />
              </Field>
            ))}
          </div>
        </Card>
        <Card className="p-6 space-y-5">
          <h2>
            <Settings2 />
            下载策略
          </h2>
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
            {(
              [
                ["Parallel", "全局并发任务", 1, 16],
                ["PerUser", "单用户并发任务", 1, 16],
                ["Interval", "Telegram 进度更新间隔（秒）", 3, 8],
                ["XTitleMaxLength", "X 标题最大长度（字符）", 5, 100],
                ["ReserveMB", "磁盘预留空间（MB）", 0, 1073741824],
                ["RetryCount", "自动重试次数", 0, 20],
                ["RetryInterval", "重试间隔（秒）", 1, 86400],
              ] as const
            ).map(([k, t, min, max]) => (
              <Field key={k} label={t}>
                <Input
                  type="number"
                  name={k}
                  key={k}
                  min={min}
                  max={max}
                  defaultValue={c[k]}
                  required
                />
              </Field>
            ))}
          </div>
          <small>
            临时失败时按固定间隔重试。次数不含首次尝试，设为 0 可关闭自动重试。Telegram 要求等待更久时以限流时间为准。
          </small>
        </Card>
        <Card className="p-6 space-y-5">
          <div className="row">
            <h2>
              <ShieldCheck />
              运行依赖
            </h2>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => refetch()}
            >
              <RefreshCw />
              重新检测
            </Button>
          </div>
          <div className="flex gap-3 flex-wrap">
            {Object.entries(tools || {}).map(([k, v]) => (
              <span key={k} className={"pill " + (v ? "completed" : "failed")}>
                {k} · {v ? "可用" : "缺失"}
              </span>
            ))}
          </div>
        </Card>
        <div className="flex justify-end">
          <Button>
            <Check />
            保存设置
          </Button>
        </div>
      </form>
    </>
  );
}
export function Logs() {
  const { data, refetch, error } = useQuery({
    queryKey: ["logs"],
    queryFn: () => api<{ at: number; msg: string }[]>("/logs"),
    refetchInterval: 10000,
  });
  return (
    <>
      <Head title="系统日志" note="最近 300 条运行和操作记录。">
        <Button variant="outline" onClick={() => refetch()}>
          <RefreshCw />
          刷新
        </Button>
      </Head>
      <Card className="divide-y">
        {error?.message}
        {data?.map((l, i) => (
          <div className="px-5 py-3 flex flex-wrap gap-3 break-all" key={i}>
            <span className="text-muted-foreground tabular-nums">
              {date(l.at)}
            </span>
            {l.msg}
          </div>
        ))}
      </Card>
    </>
  );
}
