import { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import {
  LayoutDashboard,
  FolderOpen,
  ArrowDownToLine,
  HardDrive,
  Users,
  History,
  Trash2,
  Settings,
  Logs,
  Menu,
  ChevronRight,
  Moon,
  Sun,
  LogOut,
  ShieldCheck,
  ArrowRight,
  Send,
  FileImage,
  FileVideo,
  LockKeyhole,
  CloudDownload,
} from "lucide-react";
import {
  api,
  base,
  client,
  run,
  Brand,
  Field,
  Input,
  Button,
  Toast,
  type State,
  readPreference,
  savePreference,
} from "./common";
import { Dashboard, Tasks } from "./tasks";
import { Files, Trash } from "./files";
import { Access, Settings as Preferences, Logs as Journal } from "./settings";
import "./style.css";

const pages = [
  "仪表盘",
  "下载任务",
  "文件管理",
  "存储管理",
  "用户管理",
  "下载记录",
  "回收站",
  "系统设置",
  "系统日志",
];
const icons = [
  LayoutDashboard,
  ArrowDownToLine,
  FolderOpen,
  HardDrive,
  Users,
  History,
  Trash2,
  Settings,
  Logs,
];
const hashes = [
  "dashboard",
  "tasks",
  "files",
  "storage",
  "users",
  "history",
  "trash",
  "settings",
  "logs",
];
const current = () => Math.max(0, hashes.indexOf(location.hash.slice(1)));
type VersionInfo = {
  current: string;
  latest: string;
  releaseUrl: string;
  updateAvailable: boolean;
};

function Versions() {
  const { data, isPending } = useQuery({
    queryKey: ["version"],
    queryFn: () => api<VersionInfo>("/version"),
    refetchInterval: 15 * 60 * 1000,
  });
  const placeholder = isPending ? "查询中…" : "暂时无法获取";
  return (
    <dl className="grid grid-cols-[auto_1fr] gap-x-2 gap-y-1 px-2 pt-3 text-xs text-muted-foreground">
      <dt>当前版本</dt>
      <dd className="text-right break-all">{data?.current || placeholder}</dd>
      <dt>最新版本</dt>
      <dd className="text-right break-all">
        {data?.latest ? (
          <a
            href={data.releaseUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="hover:underline"
          >
            {data.updateAvailable && (
              <span className="block font-medium text-primary">有新版本</span>
            )}
            {data.latest} ↗
          </a>
        ) : placeholder}
      </dd>
    </dl>
  );
}

function Console() {
  const [page, show] = useState(current),
    [expanded, expand] = useState(false),
    [live, setLive] = useState(false);
  const [dark, theme] = useState(() => readPreference("theme") === "dark");
  const { data: s, error } = useQuery({
    queryKey: ["state"],
    queryFn: () => api<State>("/state"),
    refetchInterval: live ? false : 5000,
  });
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    savePreference("theme", dark ? "dark" : "light");
  }, [dark]);
  useEffect(() => {
    const navigate = () => show(current());
    window.addEventListener("hashchange", navigate);
    const stream = new EventSource(base + "/events");
    stream.onmessage = (e) => {
      setLive(true);
      client.setQueryData(["state"], JSON.parse(e.data));
    };
    stream.onerror = () => setLive(false);
    return () => {
      stream.close();
      window.removeEventListener("hashchange", navigate);
    };
  }, []);
  function go(n: number) {
    location.hash = hashes[n];
    show(n);
    expand(false);
    window.scrollTo(0, 0);
  }
  if (!s)
    return <div className="p-12">{error?.message || "正在连接服务…"}</div>;
  return (
    <div className="workspace">
      {expanded && (
        <div
          onClick={() => expand(false)}
          className="fixed inset-0 bg-black/30 z-30 lg:hidden"
        />
      )}
      <nav className={expanded ? "open" : ""}>
        <div className="px-3 pt-2 pb-4">
          <Brand />
        </div>
        {pages.map((p, i) => {
          const Icon = icons[i];
          return (
            <div key={p}>
              {[0, 3, 7].includes(i) && (
                <small className="mx-3 mb-2 mt-5 font-medium text-[11px] tracking-widest">
                  {i === 0 ? "工作空间" : i === 3 ? "管理" : "系统"}
                </small>
              )}
              <button
                onClick={() => go(i)}
                aria-current={page === i ? "page" : undefined}
              >
                <Icon />
                {p}
                {i === 1 && s.active + s.queued + s.decisions > 0 && (
                  <b className="ml-auto text-xs">
                    {s.active + s.queued + s.decisions}
                  </b>
                )}
              </button>
            </div>
          );
        })}
        <div className="mt-auto pt-8">
          <div className="bg-muted/80 rounded-xl p-4">
            <div className="flex items-center gap-2 font-medium">
              <Send size={16} /> Telegram Bot
            </div>
            <div className="flex items-center mt-2 gap-2 text-xs text-muted-foreground">
              <i className={s.status === "在线" ? "online" : ""} />
              {s.status}
            </div>
          </div>
          <Versions />
        </div>
      </nav>
      <div className="min-w-0">
        <div className="topbar">
          <Button
            className="lg:hidden"
            aria-label="导航"
            size="icon"
            variant="ghost"
            onClick={() => expand(true)}
          >
            <Menu />
          </Button>
          <span className="hidden sm:flex items-center text-muted-foreground gap-2">
            控制台
            <ChevronRight size={15} />
          </span>
          <b>{pages[page]}</b>
          <div className="flex-1" />
          <span className="hidden sm:flex items-center gap-2 text-xs text-muted-foreground mr-3">
            <i className={live ? "online" : ""} />
            {live ? "实时更新" : "定时刷新"}
          </span>
          <Button
            aria-label="切换主题"
            variant="ghost"
            size="icon"
            onClick={() => theme(!dark)}
          >
            {dark ? <Sun /> : <Moon />}
          </Button>
          <div className="border-l pl-4 ml-2 flex items-center gap-2">
            <span className="square rounded-full size-8">
              <ShieldCheck />
            </span>
            <b className="hidden sm:block">管理员</b>
            <Button
              title="退出登录"
              size="icon"
              variant="ghost"
              onClick={() =>
                run(async () => {
                  await api("/auth/logout", {});
                  location.reload();
                }, "")
              }
            >
              <LogOut />
            </Button>
          </div>
        </div>
        <main key={page}>
          {page === 0 ? (
            <Dashboard s={s} go={go} />
          ) : page === 1 || page === 5 ? (
            <Tasks history={page === 5} s={s} />
          ) : page === 2 ? (
            <Files stores={s.config.Stores} />
          ) : page === 3 || page === 4 ? (
            <Access s={s} users={page === 4} />
          ) : page === 6 ? (
            <Trash stores={s.config.Stores} />
          ) : page === 7 ? (
            <Preferences s={s} />
          ) : (
            <Journal />
          )}
        </main>
      </div>
    </div>
  );
}
function App() {
  const { data, error, refetch } = useQuery({
    queryKey: ["auth"],
    queryFn: () => api<{ setup: boolean; ok: boolean }>("/auth"),
  });
  const [busy, lock] = useState(false);
  if (error) return <div className="p-10">{error.message}</div>;
  if (!data) return null;
  if (data.ok) return <Console />;
  return (
    <div className="login">
      <div className="loginbox">
        <div className="art">
          <div className="orbit">
            <div className="fly">
              <Send size={65} strokeWidth={1.5} fill="#ffffff30" />
            </div>
            <span>
              <FileVideo />
            </span>
            <span>
              <FileImage />
            </span>
            <span>
              <CloudDownload />
            </span>
          </div>
          <div>
            <h1>从聊天到存储</h1>
            <p>转发媒体文件，集中管理每一次下载。</p>
          </div>
        </div>
        <div className="p-8 sm:p-14 flex flex-col justify-center">
          <Brand />
          <h1 className="mt-9">
            {data.setup ? "创建管理员账号" : "登录控制台"}
          </h1>
          <p className="text-muted-foreground mt-2 mb-7">
            {data.setup
              ? "请从服务启动日志或环境变量中获取初始化密钥。"
              : "使用管理员密码访问下载与文件管理。"}
          </p>
          <form
            onSubmit={async (e) => {
              e.preventDefault();
              lock(true);
              const d = Object.fromEntries(new FormData(e.currentTarget));
              await run(async () => {
                await api("/auth/login", d);
                await refetch();
              }, "");
              lock(false);
            }}
          >
            {data.setup && (
              <Field label="初始化密钥">
                <Input
                  name="Key"
                  required
                  type="password"
                  placeholder="TGX_SETUP_KEY"
                  autoComplete="off"
                />
              </Field>
            )}
            <Field label="管理员密码">
              <Input
                name="Password"
                type="password"
                required
                minLength={10}
                autoComplete={data.setup ? "new-password" : "current-password"}
                placeholder={data.setup ? "设置至少 10 位密码" : "请输入密码"}
              />
            </Field>
            <Button size="lg" disabled={busy}>
              {busy ? "请稍候…" : data.setup ? "创建并进入控制台" : "登录"}
              <ArrowRight />
            </Button>
          </form>
          <small className="mt-6 flex gap-2 items-center">
            <LockKeyhole size={14} />
            仅限授权管理员访问
          </small>
        </div>
      </div>
    </div>
  );
}
createRoot(document.getElementById("root")!).render(
  <QueryClientProvider client={client}>
    <App />
    <Toast />
  </QueryClientProvider>,
);
