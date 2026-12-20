import { useEffect, useRef, useState, type ReactNode } from "react";
import { QueryClient } from "@tanstack/react-query";
import { X, Inbox, Send, CheckCircle2, AlertCircle } from "lucide-react";
import { Button } from "./components/ui/button";
export { Button };
export { Input } from "./components/ui/input";
export { Card } from "./components/ui/card";
export type Store = {
  ID: string;
  Type: string;
  Name: string;
  Path: string;
  Host: string;
  Port: number;
  Share: string;
  Domain: string;
  Root: string;
  URL: string;
  TLS: string;
  User: string;
};
export type Prefs = {
  Ask: string;
  Group: string;
  File: string;
  Folder: string;
};
export type User = {
  Prefs: Prefs;
  ID: number;
  Name: string;
  Allowed: string[];
  Default: string;
};
export type Config = {
  Web: {
    Enabled: boolean;
    Dynamic: boolean;
    Manual: boolean;
    Video: boolean;
    Audio: boolean;
    Images: boolean;
    Auto: boolean;
    Preview: boolean;
    Height: number;
    LightSeconds: number;
    BrowserSeconds: number;
    Browsers: number;
    Limit: number;
    Hours: number;
  };
  Defaults: Prefs;
  Stores: Store[];
  Users: User[];
  Parallel: number;
  PerUser: number;
  Interval: number;
  XTitleMaxLength: number;
  ReserveMB: number;
  RetryCount: number;
  RetryInterval: number;
  APIID: number;
  Token: string;
  Hash: string;
  Proxy: string;
  Exit: "" | "direct" | "socks5" | "xray";
  NodeID: string;
  ProxyDNS: { Enabled: boolean; URL: string };
  ChinaBypass: {
    Enabled: boolean;
    URLs: string[] | null;
    DownloadExit: "direct" | "xray";
    AutoUpdate: boolean;
    IntervalHours: number;
  };
  Version: number;
};
export type Task = {
  Web?: {
    Title: string;
    Warning: string;
    Page: number;
    Version: number;
    Deep: boolean;
    CanDeep: boolean;
    Preview: boolean;
    Candidates: {
      Key: string;
      Name: string;
      Kind: string;
      Format: string;
      Size: number;
      Duration: number;
      Heights: number[] | null;
      Height: number;
      Selected: boolean;
    }[];
  };
  Prompt: {
    Expires: number;
    Folder: boolean;
    Original: string;
    Default: string;
    Suggested: string;
    Draft: string;
  } | null;
  Title: string;
  Dir: string;
  Conflict: {
    TaskID: number;
    At: number;
    Expires: number;
    Existing: number;
    Directory: string;
    Fill: boolean;
  } | null;

  ID: number;
  User: number;
  Created: number;
  Started: number;
  Finished: number;
  Next: number;
  Source: string;
  Link: string;
  State: string;
  Error: string;
  Target: Store;
  Items: {
    Original: string;
    Caption: string;
    Status: string;
    Bytes: number;
    Name: string;
    Path: string;
    Error: string;
    Size: number;
    Skipped: boolean;
  }[];
  Current: number;
  Attempts: number;
  Bytes: number;
  Speed: number;
};
export type State = {
  proxyHost: string;
  storageStatus: Record<string, string>;
  config: Config;
  status: string;
  total: number;
  free: number;
  active: number;
  queued: number;
  decisions: number;
  speed: number;
  completed: number;
  failed: number;
  volume: number;
  daily: number[];
  tasks: Task[];
  count: number;
};
export const client = new QueryClient({
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
});
export const base = "/api/v1";
export async function api<T = boolean>(
  path: string,
  body?: unknown,
  method = body === undefined ? "GET" : "POST",
): Promise<T> {
  const res = await fetch(base + path, {
    method,
    headers: { "X-TGX": "1" },
    body: body instanceof File ? body : JSON.stringify(body),
  });
  if (res.status === 401) {
    location.reload();
    throw Error("请重新登录");
  }
  if (!res.ok) throw Error((await res.text()).trim() || "请求失败");
  return res.json();
}
export function toast(text: string, bad = false) {
  window.dispatchEvent(new CustomEvent("notice", { detail: { text, bad } }));
}
export function Toast() {
  const [msg, set] = useState<{ text: string; bad: boolean }>();
  useEffect(() => {
    let timer: number;
    const handle = (e: Event) => {
      set((e as CustomEvent).detail);
      clearTimeout(timer);
      timer = window.setTimeout(() => set(undefined), 3800);
    };
    window.addEventListener("notice", handle);
    return () => {
      window.removeEventListener("notice", handle);
      clearTimeout(timer);
    };
  }, []);
  return msg ? (
    <div
      role="status"
      className="fixed bottom-8 z-100 left-1/2 -translate-x-1/2 flex gap-2 items-center px-5 py-3 rounded-xl shadow-xl text-white bg-slate-900 w-max max-w-[92vw] break-words"
    >
      {msg.bad ? (
        <AlertCircle className="text-rose-400" />
      ) : (
        <CheckCircle2 className="text-emerald-400" />
      )}
      {msg.text}
    </div>
  ) : null;
}
export async function run(fn: () => Promise<unknown>, text = "操作成功") {
  try {
    await fn();
    if (text) toast(text);
    return true;
  } catch (e) {
    toast((e as Error).message, true);
    return false;
  }
}
export function bytes(n: number) {
  let u = 0;
  while (n >= 1024 && u < 4) {
    u++;
    n /= 1024;
  }
  return (
    Number(n.toFixed(u > 0 ? 2 : 0)) + " " + ["B", "KB", "MB", "GB", "TB"][u]
  );
}
export const date = (s: number) =>
  new Date(s * 1000).toLocaleString("zh-CN", { hour12: false });
export function Brand() {
  return (
    <div className="flex items-center gap-3">
      <div className="brand">
        <Send strokeWidth={2.3} />
      </div>
      <b className="text-[23px] tracking-tight">TG-X</b>
    </div>
  );
}
export function Modal({
  title,
  children,
  close,
  wide = false,
}: {
  title: string;
  children: ReactNode;
  close: () => void;
  wide?: boolean;
}) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    ref.current?.focus();
  }, []);
  return (
    <div
      className="overlay"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) close();
      }}
      onKeyDown={(e) => {
        if (e.key === "Escape") close();
      }}
    >
      <div
        ref={ref}
        role="dialog"
        aria-modal
        tabIndex={-1}
        aria-label={title}
        className={"dialog " + (wide ? "max-w-4xl" : "max-w-lg")}
      >
        <header>
          <h2 className="truncate">{title}</h2>
          <Button variant="ghost" size="icon" aria-label="关闭" onClick={close}>
            <X />
          </Button>
        </header>
        {children}
      </div>
    </div>
  );
}
export function Empty({ text }: { text: string }) {
  return (
    <div className="flex flex-col items-center justify-center gap-3 py-14 text-muted-foreground">
      <div className="p-4 rounded-full bg-muted">
        <Inbox size={26} />
      </div>
      {text}
    </div>
  );
}
export function Field({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <label className="field">
      <span>{label}</span>
      {children}
    </label>
  );
}
export function Head({
  title,
  note,
  children,
}: {
  title: string;
  note: string;
  children?: ReactNode;
}) {
  return (
    <div className="flex flex-wrap gap-4 justify-between items-center mb-6">
      <div>
        <h1>{title}</h1>
        <p className="text-muted-foreground mt-1.5">{note}</p>
      </div>
      {children}
    </div>
  );
}

export function readPreference(key: string) {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

export function savePreference(key: string, value: string) {
  try {
    if (value) localStorage.setItem(key, value);
    else localStorage.removeItem(key);
  } catch {
    // 浏览器禁用存储时仍保留当前页面的选择。
  }
}
