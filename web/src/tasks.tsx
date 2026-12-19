import { Fragment, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Plus,
  ChevronDown,
  ChevronRight,
  ArrowDownToLine,
  Database,
  CircleCheck,
  Gauge,
  ArrowRight,
  FolderDown,
  HardDrive,
  Send,
  Globe,
  Ellipsis,
  Search,
  File,
  TrendingUp,
} from "lucide-react";
import {
  Button,
  Card,
  Modal,
  Field,
  Input,
  Empty,
  Head,
  api,
  base,
  client,
  run,
  bytes,
  date,
  type Task,
  type State,
} from "./common";
export const labels: Record<string, string> = {
  queued: "等待下载",
  decision: "等待选择",
  media_select: "等待媒体选择",
  naming: "等待命名",
  xconfirm: "等待本人确认 X 账号",
  uploading: "远程传输",
  verifying: "远程校验",
  skipped: "已跳过",
  waiting: "等待重试",
  resolving: "解析中",
  downloading: "下载中",
  processing: "处理中",
  cancelling: "取消中",
  completed: "已完成",
  failed: "下载失败",
  partial: "部分成功",
  cancelled: "已取消",
};
function title(j: Task) {
  if (j.Web?.Title) return j.Web.Title;
  if (j.Items.length > 1)
    return (
      j.Title ||
      (j.Dir && j.Dir !== j.Target.Path
        ? j.Dir.split("/").pop()
        : j.Source + " 媒体组")
    );
  return j.Items[j.Current]?.Name || j.Link || "等待解析";
}
function sums(j: Task) {
  let got = j.Bytes,
    total = 0,
    known = j.Items.length > 0;
  for (const it of j.Items) {
    if (it.Path) got += it.Size;
    total += it.Size;
    if (!it.Size) known = false;
  }
  return { got, total: known ? total : 0 };
}
export function NewTask({ s }: { s: State }) {
  const [open, set] = useState(false);
  const users = s.config.Users;
  return (
    <>
      <Button
        disabled={!users.length}
        title={users.length ? "添加网页或 X 帖子" : "请先设置存储并授权用户"}
        onClick={() => set(true)}
      >
        <Plus />
        新建任务
      </Button>
      {open && (
        <Modal title="下载网页媒体或 X 帖子" close={() => set(false)}>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              const d = new FormData(e.currentTarget);
              run(async () => {
                await api("/tasks", {
                  User: Number(d.get("user")),
                  Link: d.get("link"),
                  Force: d.has("force"),
                  Deep: d.has("deep"),
                });
                set(false);
                client.invalidateQueries({ queryKey: ["tasks"] });
              }, "已加入下载队列");
            }}
          >
            <Field label="网页、媒体直链或 X / Twitter 帖子链接">
              <Input
                required
                name="link"
                type="url"
                placeholder="https://example.com/video"
              />
            </Field>
            {s.config.Web.Enabled && s.config.Web.Dynamic && s.config.Web.Manual && (
              <label>
                <input type="checkbox" name="deep" /> 轻量解析后继续深度解析网页
              </label>
            )}
            <Field label="用户与目标目录">
              <select name="user">
                {users.map((u) => (
                  <option key={u.ID} value={u.ID}>
                    {u.Name || u.ID} · {u.Default}
                  </option>
                ))}
              </select>
            </Field>
            <label>
              <input type="checkbox" name="force" /> 即使文件已存在也重新下载
            </label>
            <Button>开始下载</Button>
          </form>
        </Modal>
      )}
    </>
  );
}
function ItemList({ job, detail = false }: { job: Task; detail?: boolean }) {
  return (
    <div className="grid gap-2 whitespace-normal min-w-0">
      {job.Items.map((item, i) => (
        <div key={i} className="p-3 bg-muted rounded-lg break-all">
          <div className="row">
            <b className="flex-1">
              {String(i + 1).padStart(2, "0")} · {item.Name}
            </b>
            <span className={"pill " + item.Status}>
              {item.Status === "existing"
                ? "已存在"
                : item.Status === "missing"
                  ? "缺失"
                  : labels[item.Status]}
            </span>
          </div>
          <small>
            {item.Bytes > 0 && item.Status !== "completed"
              ? bytes(item.Bytes) + (item.Size ? " / " : "")
              : ""}
            {item.Size ? bytes(item.Size) : !item.Bytes ? "大小未知" : ""}
            {["downloading", "uploading"].includes(item.Status) &&
              item.Size > 0 &&
              " · " +
                Math.min(100, (100 * item.Bytes) / item.Size).toFixed(1) +
                "%"}
          </small>
          {["downloading", "uploading"].includes(item.Status) && (
            <progress
              className="mt-2"
              value={item.Size ? item.Bytes : undefined}
              max={item.Size || 1}
            />
          )}
          {item.Error && <p className="text-red-500 mt-1">{item.Error}</p>}
          {detail && (
            <>
              {item.Path && <small>保存位置 · {item.Path}</small>}
              {item.Original && <small>原始名称 · {item.Original}</small>}
              {item.Caption && (
                <details className="mt-2 text-xs text-muted-foreground">
                  <summary className="cursor-pointer">原始说明</summary>
                  <p className="whitespace-pre-wrap mt-2">{item.Caption}</p>
                </details>
              )}
            </>
          )}
        </div>
      ))}
    </div>
  );
}
function MediaPicker({ job }: { job: Task }) {
  const [busy, setBusy] = useState(false);
  const [preview, show] = useState("");
  const [failed, setFailed] = useState(false);
  const web = job.Web!;
  const offset = web.Page * 8;
  const items = web.Candidates;
  const selected = items.filter((item) => item.Selected);
  const unknown = selected.filter((item) => !item.Size).length;
  const path = `/tasks/${job.ID}/media`;
  async function change(Action: string, Index = 0, Height = 0) {
    setBusy(true);
    await run(async () => {
      await api(path, { Action, Index, Height, Version: web.Version });
      await Promise.all(["tasks", "state"].map((key) => client.invalidateQueries({ queryKey: [key] })));
    }, "");
    setBusy(false);
  }
  return (
    <fieldset disabled={busy} className="space-y-3 min-w-0">
      <h2 className="break-all">{web.Title || "网页媒体"}</h2>
      <small>{web.Deep ? "深度解析" : "轻量解析"} · 共 {items.length} 项 · {date(job.Next)} 前选择</small>
      {web.Warning && <p>{web.Warning}</p>}
      <div className="flex gap-2 flex-wrap">
        <Button variant="outline" onClick={() => change("all")}>全选</Button>
        <Button variant="outline" onClick={() => change("invert")}>反选</Button>
        <Button variant="outline" onClick={() => change("clear")}>清空</Button>
        {web.CanDeep && <Button variant="outline" onClick={() => change("deep")}>深度解析</Button>}
      </div>
      {items.slice(offset, offset + 8).map((item, pos) => {
        const index = offset + pos;
        const url = `${base}${path}/${index}?version=${web.Version}`;
        return (
          <div key={item.Key} className="rounded-lg p-3 bg-muted space-y-2">
            <label className="break-all">
              <input type="checkbox" checked={item.Selected} onChange={() => change("toggle", index)} />
              {index + 1}. {item.Name}
            </label>
            <div className="flex gap-2 items-center flex-wrap">
              <small>
                {item.Kind} · {item.Format} · {item.Size ? bytes(item.Size) : "大小未知"}
                {item.Duration > 0 && ` · ${Math.floor(item.Duration / 60)}:${String(item.Duration % 60).padStart(2, "0")}`}
              </small>
              {!!item.Heights?.[0] && (
                <select aria-label={`媒体 ${index + 1} 画质`} className="max-w-40" value={item.Height}
                  onChange={(event) => change("quality", index, Number(event.target.value))}>
                  <option value={0}>自动最高</option>
                  {item.Heights.filter(Boolean).map((height) => <option key={height} value={height}>{height}P</option>)}
                </select>
              )}
              {web.Preview && item.Kind !== "音频" && (
                <Button size="sm" variant="outline" onClick={() => { setFailed(false); show(preview === url ? "" : url); }}>
                  {preview === url ? "收起预览" : "预览"}
                </Button>
              )}
            </div>
            {preview === url && (failed ? <small>无法生成预览，可继续下载</small> :
              <img src={url} alt={item.Name} onError={() => setFailed(true)} className="rounded-lg max-h-64 mx-auto" />)}
          </div>
        );
      })}
      {items.length > 8 && <div className="row">
        <Button disabled={!offset} variant="outline" onClick={() => change("page", offset - 8)}>上一页</Button>
        {web.Page + 1} / {Math.ceil(items.length / 8)}
        <Button disabled={offset + 8 >= items.length} variant="outline" onClick={() => change("page", offset + 8)}>下一页</Button>
      </div>}
      <div className="flex flex-wrap gap-2 items-center justify-between">
        <small>已选 {bytes(selected.reduce((sum, item) => sum + item.Size, 0))}{unknown > 0 && ` + ${unknown} 项大小未知`}</small>
        <Button disabled={!selected.length} onClick={() => change("confirm")}>下载选中 ({selected.length})</Button>
      </div>
    </fieldset>
  );
}

export function TaskTable({ jobs }: { jobs: Task[] }) {
  const [expanded, expand] = useState(0);
  const [id, set] = useState(0),
    j = jobs.find((t) => t.ID === id);
  function act(action: string, body: unknown = {}) {
    run(async () => {
      await api("/tasks/" + id + "/" + action, body);
      set(0);
      client.invalidateQueries({ queryKey: ["tasks"] });
      client.invalidateQueries({ queryKey: ["state"] });
    });
  }
  if (!jobs.length) return <Empty text="暂无下载任务" />;
  return (
    <>
      <div className="scroll">
        <table>
          <thead>
            <tr>
              <th>文件名称</th>
              <th>存储目录</th>
              <th>下载进度</th>
              <th>状态</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {jobs.map((t) => {
              const { total, got } = sums(t);
              return (
                <Fragment key={t.ID}>
                  <tr className="cursor-pointer" onClick={() => set(t.ID)}>
                    <td>
                      <div className="flex items-center gap-3">
                        <span
                          className={
                            "square " + (t.Source === "X" ? "slate" : "")
                          }
                        >
                          {t.Source === "X" ? <b>𝕏</b> : t.Source === "Web" ? <Globe /> : <Send />}
                        </span>
                        <div>
                          <b className="block truncate max-w-[clamp(150px,20vw,380px)]">
                            {title(t)}
                          </b>
                          {t.Items.length > 1 && (
                            <button
                              className="text-xs mt-1 flex gap-1 items-center text-primary"
                              aria-expanded={expanded === t.ID}
                              onClick={(e) => {
                                e.stopPropagation();
                                expand(expanded === t.ID ? 0 : t.ID);
                              }}
                            >
                              {expanded === t.ID ? (
                                <ChevronDown />
                              ) : (
                                <ChevronRight />
                              )}
                              {
                                t.Items.filter((it) => it.Path || it.Skipped)
                                  .length
                              }
                              /{t.Items.length} 个文件
                            </button>
                          )}
                          <small>
                            #{t.ID} · {t.Source} · {date(t.Created)}
                          </small>
                        </div>
                      </div>
                    </td>
                    <td>
                      <div className="max-w-44 truncate" title={t.Dir}>
                        {t.Dir && t.Dir !== t.Target.Path
                          ? t.Target.Name + " / " + t.Dir.split("/").pop()
                          : t.Target.Name}
                      </div>
                    </td>
                    <td>
                      <div className="flex justify-between gap-3 text-xs">
                        {bytes(got)}
                        {total > 0 ? " / " + bytes(total) : ""}
                        <span>{t.Speed ? bytes(t.Speed) + "/s" : ""}</span>
                      </div>
                      {!t.Finished &&
                        !["decision", "naming", "xconfirm", "media_select"].includes(t.State) && (
                          <progress
                            className="mt-2"
                            value={total ? got : undefined}
                            max={total || 1}
                          />
                        )}
                    </td>
                    <td>
                      {t.State === "media_select" ? (
                        <Button size="sm">选择媒体</Button>
                      ) : t.State === "naming" ? (
                        <Button size="sm">选择名称</Button>
                      ) : t.State === "decision" ? (
                        <Button size="sm">选择处理方式</Button>
                      ) : (
                        <span className={"pill " + t.State}>
                          {labels[t.State]}
                        </span>
                      )}
                    </td>
                    <td>
                      <Button aria-label="任务详情" variant="ghost" size="icon">
                        <Ellipsis />
                      </Button>
                    </td>
                  </tr>
                  {expanded === t.ID && (
                    <tr>
                      <td colSpan={5}>
                        <ItemList job={t} />
                      </td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
          </tbody>
        </table>
      </div>
      {j && (
        <Modal
          wide={j.Items.length > 1 || !!j.Web}
          title={"任务详情 #" + j.ID}
          close={() => set(0)}
        >
          <div className="space-y-4">
            <div className="flex justify-between">
              <span className={"pill " + j.State}>{labels[j.State]}</span>
              {date(j.Created)}
            </div>
            <p>
              用户 {j.User} · {j.Source} · 目录{" "}
              <span className="break-all">
                {j.Target.Name}
                {j.Dir && j.Dir !== j.Target.Path
                  ? " / " + j.Dir.split("/").pop()
                  : ""}
              </span>
            </p>
            {j.Attempts > 0 && (
              <p>
                第 {j.Attempts} 次尝试{" "}
                {j.Started
                  ? " · 用时 " +
                    Math.max(
                      0,
                      (j.Finished || Math.floor(Date.now() / 1000)) - j.Started,
                    ) +
                    " 秒"
                  : ""}
              </p>
            )}
            {j.State === "waiting" && j.Next > 0 && (
              <p>下次重试 · {date(j.Next)}</p>
            )}
            {j.State === "xconfirm" && (
              <p>请任务本人在 Telegram 确认是否使用 X 账号，{date(j.Next)} 前未确认将自动取消。</p>
            )}
            {j.Link && <p className="break-all text-primary">{j.Link}</p>}
            {j.Error && <p className="text-red-500">{j.Error}</p>}
            {j.State === "media_select" && j.Web && <MediaPicker job={j} />}
            {j.State === "naming" && j.Prompt && (
              <div className="space-y-4 rounded-xl p-4 border bg-muted/50">
                <h2>请选择保存名称</h2>
                <small>
                  {date(j.Prompt.Expires)} 前未选择将自动使用默认规则。
                </small>
                {(
                  [
                    ["original", "保留原名", j.Prompt.Original],
                    ["caption", "使用说明", j.Prompt.Suggested],
                    ["default", "默认规则", j.Prompt.Default],
                  ] as const
                ).map(([mode, label, val]) => (
                  <button
                    key={mode}
                    className="block text-left w-full border bg-card rounded-xl p-3 hover:border-primary break-all"
                    onClick={() => act("name", { Mode: mode })}
                  >
                    <b className="text-primary mr-3">{label}</b>
                    {val}
                  </button>
                ))}
                <form
                  className="flex sm:flex-row gap-2"
                  onSubmit={(e) => {
                    e.preventDefault();
                    const fields = new FormData(e.currentTarget);
                    act("name", {
                      Mode: fields.get("mode") || "file",
                      Text: fields.get("custom"),
                    });
                  }}
                >
                  <Input
                    name="custom"
                    defaultValue={j.Prompt.Draft}
                    required
                    placeholder="自定义名称，无需扩展名"
                  />
                  {j.Prompt.Folder && (
                    <select name="mode" aria-label="命名范围">
                      <option value="both">目录和文件</option>
                      <option value="folder">仅目录</option>
                      <option value="file">仅文件</option>
                    </select>
                  )}
                  <Button>使用自定义名称</Button>
                </form>
              </div>
            )}
            {j.State === "decision" && j.Conflict && (
              <div className="p-4 rounded-xl border border-amber-500/40 bg-amber-500/5 space-y-3">
                <b>
                  发现重复文件 · 已存在 {j.Conflict.Existing} / {j.Items.length}{" "}
                  个
                </b>
                <p className="break-all">已有目录 · {j.Conflict.Directory}</p>
                <small>
                  任务 #{j.Conflict.TaskID} · {date(j.Conflict.At)}
                  <br />
                  请在 {date(j.Conflict.Expires)} 前选择，超时将取消。
                </small>
                <div className="flex gap-2 flex-wrap">
                  <Button variant="outline" onClick={() => act("skip")}>
                    跳过下载
                  </Button>
                  {j.Conflict.Fill && (
                    <Button onClick={() => act("fill")}>补齐缺失文件</Button>
                  )}
                  <Button
                    variant={j.Conflict.Fill ? "outline" : "default"}
                    onClick={() => act("copy")}
                  >
                    另存一份
                  </Button>
                </div>
              </div>
            )}
            {j.Finished > 0 && (
              <p>
                成功 {j.Items.filter((it) => it.Status === "completed").length}{" "}
                · 失败 {j.Items.filter((it) => it.Status === "failed").length} ·
                跳过 {j.Items.filter((it) => it.Skipped).length}
              </p>
            )}
            <ItemList job={j} detail />
            <div className="flex gap-2 justify-end flex-wrap">
              {j.Finished ? (
                <>
                  <Button variant="outline" onClick={() => act("force")}>
                    全部重新下载
                  </Button>
                  {j.State !== "completed" && j.State !== "skipped" && (
                    <Button onClick={() => act("retry")}>重试未完成文件</Button>
                  )}
                </>
              ) : (
                <Button variant="destructive" onClick={() => act("cancel")}>
                  取消下载
                </Button>
              )}
            </div>
          </div>
        </Modal>
      )}
    </>
  );
}
export function Tasks({ s, history }: { s: State; history: boolean }) {
  const [query, set] = useState(""),
    [status, filter] = useState("");
  const { data, error } = useQuery({
    queryKey: ["tasks"],
    queryFn: () => api<Task[]>("/tasks"),
    enabled: history,
    refetchInterval: history ? 5000 : false,
  });
  const jobs = (history ? data || s.tasks : s.tasks).filter(
    (t) =>
      !!t.Finished === history &&
      (!status || t.State === status) &&
      [
        t.ID,
        t.Title,
        t.Dir,
        t.Link,
        t.User,
        t.Target.Name,
        ...t.Items.map((it) => it.Name),
      ]
        .join(" ")
        .toLowerCase()
        .includes(query.toLowerCase()),
  );
  return (
    <>
      <Head
        title={history ? "下载记录" : "下载任务"}
        note={
          !history && s.decisions > 0
            ? s.decisions + " 个任务等待用户选择。"
            : history
              ? "查看已结束的任务与每个文件的保存结果。"
              : "查看队列、实时进度和重试状态。"
        }
      >
        <NewTask s={s} />
      </Head>
      <Card>
        <header>
          <div className="search">
            <Search />
            <Input
              placeholder="搜索文件、用户或任务编号"
              value={query}
              onChange={(e) => set(e.target.value)}
            />
          </div>
          <select
            aria-label="任务状态"
            value={status}
            onChange={(e) => filter(e.target.value)}
          >
            <option value="">所有状态</option>
            {Object.entries(labels)
              .filter(
                ([k]) =>
                  [
                    "completed",
                    "failed",
                    "partial",
                    "cancelled",
                    "skipped",
                  ].includes(k) === history,
              )
              .map(([k, v]) => (
                <option key={k} value={k}>
                  {v}
                </option>
              ))}
          </select>
        </header>
        {error ? error.message : <TaskTable jobs={jobs} />}
      </Card>
    </>
  );
}
function Chart({ daily }: { daily: number[] }) {
  const peak = Math.max(...daily, 1);
  const dots = daily.map((n, i) => [i * 100, 148 - (n / peak) * 130]);
  const line = dots
    .map(([x, y], i) =>
      i
        ? "C " +
          (x - 50) +
          " " +
          dots[i - 1][1] +
          " " +
          (x - 50) +
          " " +
          y +
          " " +
          x +
          " " +
          y
        : "M 0 " + y,
    )
    .join(" ");
  return (
    <div className="relative mt-4">
      <div className="absolute left-0 top-0 text-xs text-muted-foreground">
        {bytes(Math.max(...daily))}
      </div>
      <svg
        className="w-full h-40 overflow-visible"
        viewBox="0 0 600 160"
        preserveAspectRatio="none"
        aria-label="近七日下载量"
      >
        <defs>
          <linearGradient id="area" x1="0" x2="0" y1="0" y2="1">
            <stop stopColor="var(--primary)" stopOpacity=".25" />
            <stop offset="1" stopColor="var(--primary)" stopOpacity=".01" />
          </linearGradient>
        </defs>
        {[20, 62, 105, 148].map((y) => (
          <path
            key={y}
            d={"M0 " + y + " H600"}
            stroke="var(--border)"
            strokeDasharray="5 4"
          />
        ))}
        <path d={line + " L600 150 L0 150 Z"} fill="url(#area)" />
        <path d={line} fill="none" stroke="var(--primary)" strokeWidth="2.6" />
        {dots.map(([x, y], i) => (
          <circle
            key={i}
            cx={x}
            cy={y}
            r="4"
            fill="var(--card)"
            stroke="var(--primary)"
            strokeWidth="2"
          >
            <title>{bytes(daily[i])}</title>
          </circle>
        ))}
      </svg>
      <div className="flex justify-between text-xs text-muted-foreground">
        {daily.map((v, i) => (
          <span key={i} title={bytes(v)}>
            {i === 6
              ? "今天"
              : new Date(Date.now() - (6 - i) * 86400000)
                  .toISOString()
                  .slice(5, 10)
                  .replace("-", "/")}
          </span>
        ))}
      </div>
    </div>
  );
}
export function Dashboard({ s, go }: { s: State; go: (n: number) => void }) {
  const used = s.total ? Math.round(((s.total - s.free) * 100) / s.total) : 0;
  const steps = [
    { n: 7, t: "连接 Telegram", done: s.status === "在线" },
    { n: 3, t: "设置存储目录", done: !!s.config.Stores.length },
    { n: 4, t: "授权用户", done: !!s.config.Users.length },
  ];
  return (
    <>
      <Head title="仪表盘" note="查看下载活动和本地存储使用情况。">
        <NewTask s={s} />
      </Head>
      {steps.some((x) => !x.done) && (
        <Card className="mb-5 p-5 flex items-center flex-wrap gap-3">
          <h2 className="mr-auto">快速设置</h2>
          {steps.map(({ n, t, done }, i) => (
            <Button
              variant={done ? "ghost" : "secondary"}
              key={n}
              onClick={() => go(n)}
            >
              {done ? (
                <CircleCheck className="text-emerald-500" />
              ) : (
                i + 1 + ". "
              )}
              {t}
              <ArrowRight />
            </Button>
          ))}
        </Card>
      )}
      <div className="grid grid-cols-2 xl:grid-cols-4 gap-3 md:gap-5">
        {[
          { t: "实时下载速度", v: bytes(s.speed) + "/s", icon: Gauge, c: "" },
          { t: "进行中任务", v: s.active, icon: FolderDown, c: "violet" },
          { t: "已完成任务", v: s.completed, icon: CircleCheck, c: "green" },
          {
            t: "累计下载量",
            v: bytes(s.volume),
            icon: ArrowDownToLine,
            c: "amber",
          },
        ].map(({ t, v, icon: Icon, c }) => (
          <Card key={t} className="p-4 md:p-5">
            <div className="flex items-center gap-2 text-muted-foreground">
              <span className={"square " + c}>
                <Icon />
              </span>
              {t}
            </div>
            <strong className="block mt-4 text-2xl md:text-3xl font-semibold tabular-nums tracking-tight">
              {v}
            </strong>
          </Card>
        ))}
      </div>
      <div className="grid lg:grid-cols-[1.8fr_1fr] gap-5 my-5">
        <Card className="p-6">
          <div className="row">
            <h2>
              <TrendingUp />
              下载趋势
            </h2>
            <small>近 7 天 · UTC</small>
          </div>
          <Chart daily={s.daily} />
        </Card>
        <Card className="p-6 flex flex-col">
          <div className="row">
            <h2>
              <HardDrive />
              本地存储
            </h2>
            <Button size="sm" variant="ghost" onClick={() => go(3)}>
              管理
              <ArrowRight />
            </Button>
          </div>
          <div className="flex-1 flex gap-6 justify-center items-center py-5">
            <div
              className="ringchart"
              style={{
                background:
                  "conic-gradient(var(--primary) " + used + "%,var(--muted) 0)",
              }}
            >
              <div>
                <b className="text-2xl">{used}%</b>
                <small>已使用</small>
              </div>
            </div>
            <div className="space-y-3">
              <div>
                <small>已使用</small>
                <b>{bytes(s.total - s.free)}</b>
              </div>
              <div>
                <small>可用空间</small>
                <b>{bytes(s.free)}</b>
              </div>
            </div>
          </div>
          <div className="row text-muted-foreground text-xs">
            <span className="flex items-center gap-2">
              <Database />
              {s.config.Stores.length} 个目录
            </span>
            总计 {bytes(s.total)}
          </div>
        </Card>
      </div>
      <Card>
        <header>
          <h2>
            <File />
            最近任务
          </h2>
          <Button size="sm" variant="ghost" onClick={() => go(5)}>
            下载记录
            <ArrowRight />
          </Button>
        </header>
        <TaskTable jobs={s.tasks.slice(0, 6)} />
      </Card>
    </>
  );
}
