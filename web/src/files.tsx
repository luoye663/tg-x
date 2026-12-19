import { useState, useRef, useContext, createContext, useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Upload,
  House,
  ChevronRight,
  ArrowUp,
  FolderPlus,
  Folder,
  FileText,
  File,
  FileVideo,
  FileMusic,
  FileImage,
  Grid2X2,
  List,
  Search,
  Download,
  Trash2,
  Pencil,
  FolderInput,
  RefreshCw,
  Undo2,
  ChevronDown,
} from "lucide-react";
import {
  api,
  base,
  bytes,
  client,
  date,
  Empty,
  Input,
  Button,
  Card,
  Head,
  Field,
  Modal,
  run,
  toast,
  type Task,
  type Store,
  readPreference,
  savePreference,
} from "./common";
type Entry = {
  Name: string;
  Path: string;
  Size: number;
  Dir: boolean;
  At: number;
};
type Entries = { entries: Entry[]; truncated: boolean };
const join = (a: string, b: string) => (a && a !== "." ? a + "/" + b : b);
const StorageContext = createContext("");
const url = (store: string, p: string, view = false) =>
  base +
  "/files/content?store=" +
  store +
  "&path=" +
  encodeURIComponent(p) +
  (view ? "&preview" : "");
const type = (e: Entry) =>
  e.Dir
    ? "目录"
    : /\.(png|jpg|jpeg|webp|avif|gif|bmp)$/i.test(e.Name)
      ? "图片"
      : /\.(mov|m4v|mp4|mkv|webm|avi)$/i.test(e.Name)
        ? "视频"
        : /\.(ogg|flac|m4a|mp3|wav|opus)$/i.test(e.Name)
          ? "音频"
          : /\.(md|txt|log|csv|json|srt)$/i.test(e.Name)
            ? "文本"
            : "其他";
function icon(e: Entry) {
  const Icon = {
    目录: Folder,
    图片: FileImage,
    视频: FileVideo,
    音频: FileMusic,
    文本: FileText,
    其他: File,
  }[type(e)];
  return (
    <Icon
      className={e.Dir ? "text-amber-500 fill-amber-400/40" : "text-primary"}
    />
  );
}
function useFiles(p: string, q = "", enabled = true) {
  const store = useContext(StorageContext);
  return useQuery({
    queryKey: ["files", store, p, q],
    queryFn: () =>
      api<Entries>("/files?" + new URLSearchParams({ path: p, q, store })),
    enabled,
    staleTime: 3000,
  });
}
function Tree({
  p,
  go,
  level = 0,
}: {
  p: string;
  go: (p: string) => void;
  level?: number;
}) {
  const [open, set] = useState(!level);
  const { data } = useFiles(p, "", open);
  return (
    <div className={level ? "ml-3" : ""}>
      <div className="flex items-center gap-1 h-9">
        <button aria-label="展开目录" onClick={() => set(!open)}>
          {open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
        </button>
        <button
          className="flex items-center gap-2 hover:text-primary truncate"
          onClick={() => go(p)}
        >
          <Folder size={16} />
          {p.split("/").pop() || "全部文件"}
        </button>
      </div>
      {open &&
        data?.entries
          .filter((e) => e.Dir)
          .map((e) => (
            <Tree key={e.Path} p={e.Path} go={go} level={level + 1} />
          ))}
    </div>
  );
}
function Preview({ e, close }: { e: Entry; close: () => void }) {
  const store = useContext(StorageContext);
  const src = url(store, e.Path, true);
  const { data } = useQuery({
    queryKey: ["tasks"],
    queryFn: () => api<Task[]>("/tasks"),
  });
  const task = data?.find(
    (t) =>
      (store
        ? t.Target.ID === store
        : t.Target.Type === "local" || !t.Target.Type) &&
      t.Items.some((i) => i.Path === e.Path),
  );
  const { data: text } = useQuery({
    queryKey: ["text", store, e.Path, e.At],
    enabled: type(e) === "文本",
    queryFn: async () => {
      const r = await fetch(src, { headers: { Range: "bytes=0-262143" } });
      return r.text();
    },
  });
  return (
    <Modal title={e.Name} close={close} wide>
      <div className="rounded-xl overflow-auto max-h-[60vh] bg-muted p-2 flex justify-center items-center">
        {type(e) === "图片" ? (
          <img src={src} alt={e.Name} className="max-h-[55vh] object-contain" />
        ) : type(e) === "视频" ? (
          <video className="max-h-[55vh]" src={src} controls />
        ) : type(e) === "音频" ? (
          <audio src={src} controls />
        ) : type(e) === "文本" ? (
          <pre className="whitespace-pre-wrap w-full p-3 break-all">{text}</pre>
        ) : (
          <Empty text="此格式请下载后查看" />
        )}
      </div>
      <div className="flex items-center justify-between flex-wrap gap-3 mt-5">
        <div className="min-w-0 break-all">
          {e.Path}
          <small>
            {bytes(e.Size)} · {date(e.At)}{" "}
            {task && " · " + task.Source + " #" + task.ID}
          </small>
        </div>
        <Button asChild>
          <a href={url(store, e.Path)}>
            <Download />
            下载
          </a>
        </Button>
      </div>
    </Modal>
  );
}
const actions = {
  move: "移动",
  rename: "重命名",
  mkdir: "新建目录",
  trash: "移入回收站",
};
export function Files({ stores }: { stores: Store[] }) {
  const [id, choose] = useState(() => readPreference("fileStore"));
  const remotes = stores.filter((s) => s.Type !== "local");
  const current = remotes.some((s) => s.ID === id) ? id : "";
  useEffect(() => {
    if (id !== current) choose(current);
    savePreference("fileStore", current);
  }, [id, current]);
  return (
    <StorageContext.Provider value={current}>
      <Browser
        key={current}
        selectStore={
          <select
            aria-label="切换存储"
            value={current}
            onChange={(e) => choose(e.target.value)}
          >
            <option value="">本地文件</option>
            {remotes.map((s) => (
              <option key={s.ID} value={s.ID}>
                {s.Name} · {s.Type.toUpperCase()}
              </option>
            ))}
          </select>
        }
      />
    </StorageContext.Provider>
  );
}
function Browser({ selectStore }: { selectStore: React.ReactNode }) {
  const store = useContext(StorageContext);
  const [path, set] = useState(""),
    [query, search] = useState(""),
    [kind, filter] = useState(""),
    [grid, toggle] = useState(
      () => readPreference("fileView") !== "list",
    ),
    [sort, order] = useState("Name"),
    [selected, select] = useState<Entry[]>([]),
    [preview, show] = useState<Entry>(),
    [action, act] = useState<keyof typeof actions>(),
    [busy, lock] = useState(false);
  const pick = useRef<HTMLInputElement>(null);
  const { data, error, refetch } = useFiles(path, query);
  const dirs = path ? path.split("/") : [];
  const list = (data?.entries || [])
    .filter((e) => !kind || kind === type(e))
    .sort(
      (a, b) =>
        Number(b.Dir) - Number(a.Dir) ||
        (sort === "At"
          ? b.At - a.At
          : sort === "Size"
            ? b.Size - a.Size
            : a.Name.localeCompare(b.Name, "zh")),
    );
  function go(p: string) {
    set(p);
    search("");
    select([]);
    filter("");
  }
  function open(e: Entry) {
    if (e.Dir) go(e.Path);
    else show(e);
  }
  async function refresh() {
    select([]);
    await client.invalidateQueries({ queryKey: ["files"] });
  }
  async function upload(files: FileList | null) {
    if (!files?.length || busy) return;
    const batch = Array.from(files);
    lock(true);
    await run(async () => {
      for (const f of batch)
        await api(
          "/files/upload?store=" +
            store +
            "&path=" +
            encodeURIComponent(join(path, f.name)),
          f,
        );
    }, "上传完成");
    lock(false);
    if (pick.current) pick.current.value = "";
    refresh();
  }
  const selectedPaths = new Set(selected.map((v) => v.Path));
  function check(e: Entry) {
    const on = selectedPaths.has(e.Path);
    return (
      <input
        type="checkbox"
        aria-label={"选择 " + e.Name}
        checked={on}
        onChange={() =>
          select(
            on ? selected.filter((i) => i.Path !== e.Path) : [...selected, e],
          )
        }
      />
    );
  }
  async function change(value: string) {
    const ok = await run(async () => {
      if (action === "mkdir")
        await api("/files?store=" + store, {
          Action: "mkdir",
          Path: join(path, value),
        });
      else
        for (const e of selected)
          await api("/files?store=" + store, {
            Action: action === "trash" ? "trash" : "move",
            Path: e.Path,
            To:
              action === "rename"
                ? join(e.Path.split("/").slice(0, -1).join("/"), value)
                : join(value, e.Name),
          });
    });
    if (ok || action !== "mkdir") {
      act(undefined);
      refresh();
    }
  }
  return (
    <div
      onDragOver={(e) => e.preventDefault()}
      onDrop={(e) => {
        e.preventDefault();
        upload(e.dataTransfer.files);
      }}
    >
      <Head title="文件管理" note="选择存储位置，拖放文件到此处即可上传。">
        <div className="flex gap-2 flex-wrap">
          {selectStore}
          <Button variant="outline" onClick={() => act("mkdir")}>
            <FolderPlus />
            新建目录
          </Button>
          <input
            type="file"
            multiple
            hidden
            ref={pick}
            onChange={(e) => upload(e.target.files)}
          />
          <Button disabled={busy} onClick={() => pick.current?.click()}>
            <Upload />
            {busy ? "正在上传" : "上传文件"}
          </Button>
        </div>
      </Head>
      <Card className="flex min-h-[55vh]">
        <aside className="p-4 border-r hidden xl:block w-48 overflow-x-auto shrink-0">
          <Tree p="" go={go} />
        </aside>
        <div className="flex-1 min-w-0">
          <header>
            <div className="flex flex-wrap items-center gap-1">
              <Button
                variant="ghost"
                size="icon"
                disabled={!path}
                aria-label="返回上级"
                onClick={() => go(dirs.slice(0, -1).join("/"))}
              >
                <ArrowUp />
              </Button>
              <button
                className="flex items-center gap-2 text-primary"
                onClick={() => go("")}
              >
                <House />
                全部文件
              </button>
              {dirs.map((d, i) => (
                <button
                  className="flex items-center hover:text-primary break-all"
                  key={i}
                  onClick={() => go(dirs.slice(0, i + 1).join("/"))}
                >
                  <ChevronRight />
                  {d}
                </button>
              ))}
            </div>
            <div className="flex gap-1">
              <Button
                aria-label="刷新"
                variant="ghost"
                size="icon"
                onClick={() => {
                  refresh();
                  refetch();
                }}
              >
                <RefreshCw />
              </Button>
              <Button
                variant="ghost"
                size="icon"
                aria-label="切换视图"
                onClick={() => {
                  savePreference("fileView", grid ? "list" : "grid");
                  toggle(!grid);
                }}
              >
                {grid ? <List /> : <Grid2X2 />}
              </Button>
            </div>
          </header>
          <div className="flex flex-wrap p-4 gap-2 items-center">
            <form
              className="search mr-auto"
              onSubmit={(e) => {
                e.preventDefault();
                select([]);
                search(String(new FormData(e.currentTarget).get("q")).trim());
              }}
              key={path}
            >
              <Search />
              <Input
                defaultValue={query}
                name="q"
                placeholder="搜索当前目录及子目录"
                type="search"
                onChange={(e) => {
                  if (!e.target.value) {
                    search("");
                    select([]);
                  }
                }}
              />
            </form>
            <select
              aria-label="文件类型"
              value={kind}
              onChange={(e) => {
                filter(e.target.value);
                select([]);
              }}
            >
              <option value="">所有类型</option>
              {["目录", "图片", "视频", "音频", "文本", "其他"].map((k) => (
                <option key={k}>{k}</option>
              ))}
            </select>
            <select
              aria-label="排序"
              value={sort}
              onChange={(e) => order(e.target.value)}
            >
              <option value="Name">名称排序</option>
              <option value="At">最新修改</option>
              <option value="Size">文件大小</option>
            </select>
          </div>
          {list.length > 0 && (
            <div className="flex px-4 py-2 bg-muted/50 border-y gap-3 flex-wrap items-center min-h-12">
              <label className="inline-flex items-center gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  aria-label="全选"
                  checked={selected.length === list.length}
                  ref={(el) => {
                    if (el)
                      el.indeterminate =
                        selected.length > 0 && selected.length < list.length;
                  }}
                  onChange={(e) => select(e.target.checked ? list : [])}
                />
                全选
              </label>
              <span className="text-xs text-muted-foreground">
                共 {list.length} 项
              </span>
              {selected.length > 0 && (
                <>
                  <b>已选 {selected.length} 项</b>
                  {selected.length === 1 && (
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => act("rename")}
                    >
                      <Pencil />
                      重命名
                    </Button>
                  )}
                  <Button variant="ghost" size="sm" onClick={() => act("move")}>
                    <FolderInput />
                    移动
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => act("trash")}
                  >
                    <Trash2 />
                    删除
                  </Button>
                  <Button size="sm" variant="ghost" onClick={() => select([])}>
                    取消选择
                  </Button>
                </>
              )}
            </div>
          )}
          {data?.truncated && (
            <p className="p-4">已显示前 10000 项，请缩小搜索范围。</p>
          )}
          {error ? (
            <Empty text={error.message} />
          ) : !list.length ? (
            <Empty text={query ? "未找到匹配项" : "目录为空"} />
          ) : grid ? (
            <div className="grid grid-cols-[repeat(auto-fill,minmax(145px,1fr))] p-4 gap-3">
              {list.map((e) => (
                <div
                  key={e.Path}
                  className="rounded-lg border relative hover:border-primary"
                >
                  <div className="absolute left-1.5 top-1.5 z-10 grid place-items-center size-7 rounded-lg bg-card/95 shadow-sm">
                    {check(e)}
                  </div>
                  <button className="p-3 w-full" onClick={() => open(e)}>
                    <div className="thumb">
                      {type(e) === "图片" ? (
                        <img
                          loading="lazy"
                          src={url(store, e.Path, true)}
                          alt=""
                        />
                      ) : (
                        icon(e)
                      )}
                    </div>
                    <div className="truncate mt-2">{e.Name}</div>
                  </button>
                </div>
              ))}
            </div>
          ) : (
            <div className="scroll">
              <table className="file-list">
                <thead>
                  <tr>
                    <th aria-label="选择" />
                    <th>名称</th>
                    <th>大小</th>
                    <th>最后修改</th>
                    <th>下载</th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((e) => (
                    <tr key={e.Path}>
                      <td>{check(e)}</td>
                      <td>
                        <button
                          onClick={() => open(e)}
                          className="flex items-center gap-3 hover:text-primary max-w-full"
                        >
                          {icon(e)}
                          <span className="truncate min-w-0">
                            {query ? e.Path : e.Name}
                          </span>
                        </button>
                      </td>
                      <td>{e.Dir ? "—" : bytes(e.Size)}</td>
                      <td>{date(e.At)}</td>
                      <td>
                        {!e.Dir && (
                          <Button variant="ghost" size="icon" asChild>
                            <a aria-label="下载" href={url(store, e.Path)}>
                              <Download />
                            </a>
                          </Button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </Card>
      {preview && <Preview e={preview} close={() => show(undefined)} />}
      {action && (
        <Modal title={actions[action]} close={() => act(undefined)}>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              change(String(new FormData(e.currentTarget).get("value") || ""));
            }}
          >
            {action === "trash" ? (
              <p>
                确认删除选中的 {selected.length} 项？可在 7 天内从回收站恢复。
              </p>
            ) : (
              <Field
                label={action === "move" ? "目标目录（根目录填 .）" : "名称"}
              >
                <Input
                  autoFocus
                  name="value"
                  required
                  pattern={action === "move" ? undefined : "[^/]+"}
                  defaultValue={
                    action === "rename"
                      ? selected[0]?.Name
                      : action === "move"
                        ? path || "."
                        : ""
                  }
                />
              </Field>
            )}
            <Button variant={action === "trash" ? "destructive" : "default"}>
              确认{actions[action]}
            </Button>
          </form>
        </Modal>
      )}
    </div>
  );
}
type Recycled = { id: string; path: string; at: number; store: string };
export function Trash({ stores }: { stores: Store[] }) {
  const [snapshot, setSnapshot] = useState<Recycled[]>([]);
  const name = (id: string) =>
    !id ? "本地文件" : stores.find((s) => s.ID === id)?.Name || "不可用的存储";
  const progress = useQuery({
    queryKey: ["empty"],
    queryFn: () =>
      api<{ Running: boolean; Total: number; Success: number; Failed: number }>(
        "/trash/empty",
      ),
    refetchInterval: (q) => (q.state.data?.Running ? 800 : false),
  });
  const job = progress.data;
  useEffect(() => {
    if (job && !job.Running) {
      client.invalidateQueries({ queryKey: ["trash"] });
    }
  }, [job?.Running]);
  async function empty() {
    const ids = snapshot.map((it) => it.id);
    setSnapshot([]);
    await run(async () => {
      await api("/trash/empty", { IDs: ids });
      await progress.refetch();
      await client.invalidateQueries({ queryKey: ["trash"] });
    }, "");
  }

  const { data, refetch, error } = useQuery({
    queryKey: ["trash"],
    queryFn: () => api<Recycled[]>("/trash"),
  });
  async function change(id: string, action: string) {
    if (action === "purge" && !confirm("永久删除后无法恢复，确认继续？"))
      return;
    await run(() => api("/files", { Action: action, Path: id }));
    refetch();
    client.invalidateQueries({ queryKey: ["files"] });
  }
  return (
    <>
      <Head title="回收站" note="文件保留 7 天，恢复时会检查原位置是否被占用。">
        <Button
          variant="destructive"
          disabled={!data?.length || job?.Running}
          onClick={() => setSnapshot([...(data || [])])}
        >
          <Trash2 />
          清空回收站
        </Button>
      </Head>
      {job && job.Total > 0 && (
        <Card className="mb-4 p-4">
          {job.Running ? "正在清空" : "上次清空"} · 共 {job.Total} 项 · 成功{" "}
          {job.Success} · 失败 {job.Failed}
          {job.Running && (
            <progress
              className="mt-2"
              value={job.Success + job.Failed}
              max={job.Total}
            />
          )}
        </Card>
      )}
      {snapshot.length > 0 && (
        <Modal title="清空所有存储的回收站？" close={() => setSnapshot([])}>
          <p>
            所选 {snapshot.length}{" "}
            项将被永久删除，无法恢复。离线或失败的记录将保留。
          </p>
          <div className="my-5 space-y-2">
            {Array.from(new Set(snapshot.map((it) => it.store))).map((id) => (
              <div className="row" key={id}>
                <b>{name(id)}</b>
                <span>
                  {snapshot.filter((it) => it.store === id).length} 项
                </span>
              </div>
            ))}
          </div>
          <div className="flex justify-end gap-2">
            <Button variant="outline" onClick={() => setSnapshot([])}>
              取消
            </Button>
            <Button variant="destructive" onClick={empty}>
              确认永久删除
            </Button>
          </div>
        </Modal>
      )}
      <Card>
        {!data?.length ? (
          <Empty text={error?.message || "回收站为空"} />
        ) : (
          <div className="scroll">
            <table>
              <thead>
                <tr>
                  <th>存储</th>
                  <th>原始路径</th>
                  <th>删除时间</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {data.map((e) => (
                  <tr key={e.id}>
                    <td>{name(e.store)}</td>
                    <td>{e.path}</td>
                    <td>{date(e.at)}</td>
                    <td>
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() => change(e.id, "restore")}
                      >
                        <Undo2 />
                        恢复
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() => change(e.id, "purge")}
                      >
                        <Trash2 />
                        永久删除
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </>
  );
}
