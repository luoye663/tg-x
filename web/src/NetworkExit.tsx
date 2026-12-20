import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery } from "@tanstack/react-query";
import { Network, Plus } from "lucide-react";
import { api, Button, Card, date, Field, Input, Modal, run, toast, type Config } from "./common";
import { ProxyTest } from "./StorageEditor";

type NodeInfo = {
  Name: string;
  Protocol: string;
  Network: string;
  Security: string;
};
type SavedNode = NodeInfo & { ID: string };
type NodeState = { nodes: SavedNode[]; running: boolean; error: string };
type Fields = {
  Protocol: "vless" | "vmess" | "trojan" | "ss";
  Address: string;
  Port: number;
  Method: string;
  Params: Record<string, string>;
};
type Draft = { Name: string; Link: string; Credential: string; Fields?: Fields };

function description(node: NodeInfo) {
  return [node.Protocol, node.Network, node.Security].filter(Boolean).join(" · ").toUpperCase();
}

export function NetworkExit({ config }: { config: Config }) {
  const initial = config.Exit === "xray" ? config.NodeID : config.Exit || (config.Proxy ? "socks5" : "direct");
  const [exit, setExit] = useState(initial);
  const [editing, edit] = useState<SavedNode | null>();
  const [busy, setBusy] = useState(false);
  const [latency, setLatency] = useState<Record<string, number>>({});
  const { data, error, refetch } = useQuery({
    queryKey: ["nodes", config.Version],
    queryFn: () => api<NodeState>("/nodes"),
    refetchInterval: config.Exit === "xray" ? 5000 : false,
  });
  const nodes = data?.nodes ?? [];
  const selected = nodes.find((node) => node.ID === exit);
  async function test(ID?: string, draft?: Draft) {
    setBusy(true);
    await run(async () => {
      const result = await api<{ latency: number }>("/nodes/test", { ID, ...draft });
      if (ID && !draft) setLatency((old) => ({ ...old, [ID]: result.latency }));
      toast(`已通过节点访问 X，耗时 ${result.latency} ms`);
    }, "");
    setBusy(false);
  }
  async function change(ID?: string, body?: Draft) {
    if (!body && !confirm("确认删除该节点？")) return;
    setBusy(true);
    await run(async () => {
      await api(ID ? `/nodes/${ID}` : "/nodes", body, !body ? "DELETE" : ID ? "PUT" : "POST");
      if (!body && exit === ID) setExit(initial);
      if (ID) setLatency((old) => {
        const next = { ...old };
        delete next[ID];
        return next;
      });
      edit(undefined);
      await refetch();
    }, body ? "节点已保存" : "节点已删除");
    setBusy(false);
  }
  return (
    <Card className="p-6 space-y-4">
      <div className="row">
        <h2><Network />网络出口</h2>
        {config.Exit === "xray" && data && (
          <span className={"pill " + (data.running ? "completed" : "")}>
            {data.running ? "Xray 运行中" : "Xray 未就绪，正在重试"}
          </span>
        )}
      </div>
      {data?.error && <p role="alert">{data.error}</p>}
      {error && <p role="alert">读取节点失败：{error.message}</p>}
      <Field label="Telegram、X 和网页媒体共用出口">
        <select name="Exit" value={exit} onChange={(event) => setExit(event.target.value)} required>
          <option value="direct">直连</option>
          <option value="socks5">SOCKS5 代理</option>
          {!selected && exit !== "direct" && exit !== "socks5" && <option value={exit}>Xray · 节点未加载</option>}
          {nodes.map((node) => <option key={node.ID} value={node.ID}>Xray · {node.Name}</option>)}
        </select>
      </Field>
      <div hidden={exit !== "socks5"}>
        <Field label="SOCKS5 代理">
          <Input name="Proxy" defaultValue={config.Proxy} required={exit === "socks5"} spellCheck={false} autoComplete="off" placeholder="socks5://host:port" />
        </Field>
        <ProxyTest />
      </div>
      {selected && <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => test(selected.ID)}>测试所选出口</Button>}
      <small>保存系统设置后切换出口。选择新节点时会先测试访问 X，失败则保留原出口。</small>
      <NetworkPolicy config={config} />
      <div className="row">
        <b>Xray 节点</b>
        <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => edit(null)}><Plus />添加节点</Button>
      </div>
      {nodes.map((node) => (
        <div key={node.ID} className="row flex-wrap gap-2 border-t pt-3">
          <div className="min-w-0 break-all">
            <b>{node.Name}</b>{config.NodeID === node.ID && <span className="pill ml-2">当前出口</span>}
            <small>{description(node)}{latency[node.ID] != null && ` · ${latency[node.ID]} ms`}</small>
          </div>
          <div className="flex gap-1">
            <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => test(node.ID)}>测试</Button>
            <Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => edit(node)}>编辑</Button>
            <Button type="button" size="sm" variant="ghost" disabled={busy || node.ID === config.NodeID} onClick={() => change(node.ID)}>删除</Button>
          </div>
        </div>
      ))}
      {editing !== undefined && createPortal(
        <NodeEditor node={editing} busy={busy} close={() => !busy && edit(undefined)} test={test} save={change} />,
        document.body,
      )}
    </Card>
  );
}

type RuleStatus = {
  updated: number;
  next: number;
  failure: string;
  loading: boolean;
  paused: boolean;
  ipv4: number;
  ipv6: number;
};

function NetworkPolicy({ config }: { config: Config }) {
  const policy = config.ChinaBypass;
  const [dns, setDNS] = useState(config.ProxyDNS.Enabled);
  const [enabled, setEnabled] = useState(policy.Enabled);
  const [busy, setBusy] = useState(false);
  const { data, error, refetch } = useQuery({
    queryKey: ["networkRules", config.Version],
    queryFn: () => api<RuleStatus>("/network/rules"),
    enabled: policy.Enabled,
    refetchInterval: 10000,
  });
  async function refresh() {
    setBusy(true);
    await run(() => api("/network/rules/refresh", {}), "大陆 IP 规则已更新");
    await refetch();
    setBusy(false);
  }
  return (
    <div className="space-y-4 border-y py-4">
      <label>
        <input type="checkbox" name="proxyDNS" checked={dns} onChange={(event) => setDNS(event.target.checked)} /> 通过代理解析 DNS
      </label>
      <div hidden={!dns} className="space-y-2">
        <Field label="DoH 服务地址">
          <Input name="dohURL" required={dns} autoComplete="off" spellCheck={false} defaultValue={config.ProxyDNS.URL} />
        </Field>
        <small>适用于 SOCKS5 和 Xray。解析失败时不回退到本地 DNS。</small>
      </div>
      <label>
        <input type="checkbox" name="chinaBypass" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} /> 绕过中国大陆（仅 Xray）
      </label>
      <div hidden={!enabled} className="space-y-3">
        <Field label="大陆 IP 列表 URL（每行一个 HTTPS 地址）">
          <textarea name="ruleURLs" required={enabled} spellCheck={false} rows={3} className="w-full rounded-lg border p-3" defaultValue={policy.URLs?.join("\n") ?? ""} placeholder="https://example.com/china-ip.txt" />
        </Field>
        <small>所有 Xray 节点共用。列表每行一个 IPv4、IPv6 地址或 CIDR，匹配的公网 IP 从容器直连。</small>
        <div className="grid gap-4 md:grid-cols-2">
          <Field label="规则下载出口">
            <select name="ruleExit" defaultValue={policy.DownloadExit}>
              <option value="xray">通过 Xray 节点</option>
              <option value="direct">直连</option>
            </select>
          </Field>
          <Field label="更新间隔（1–720 小时）">
            <Input name="ruleHours" type="number" min={1} max={720} required defaultValue={policy.IntervalHours} />
          </Field>
        </div>
        <label><input name="ruleAuto" type="checkbox" defaultChecked={policy.AutoUpdate} /> 自动更新</label>
        <small>首次启用或更换列表时，保存设置会先下载规则。立即更新使用已保存的设置。</small>
        {error && <p role="alert">{error.message}</p>}
        {data && <div className="space-y-2 bg-muted rounded-xl p-4">
          <div className="row flex-wrap gap-2">
            <b>{data.updated ? "已加载" : "未加载"} · IPv4 {data.ipv4} · IPv6 {data.ipv6}</b>
            <Button type="button" variant="outline" size="sm" onClick={refresh} disabled={busy || data.loading || data.paused}>
              {busy || data.loading ? "更新中…" : "立即更新"}
            </Button>
          </div>
          <small>上次成功：{data.updated ? date(data.updated) : "暂无"} · 下次更新：{data.paused ? "等待 Xray 出口" : data.next ? date(data.next) : "已关闭"}</small>
          {data.failure && <p role="alert">{data.failure}</p>}
        </div>}
      </div>
    </div>
  );
}

function NodeEditor({ node, busy, close, test, save }: {
  node: SavedNode | null;
  busy: boolean;
  close: () => void;
  test: (id?: string, draft?: Draft) => void;
  save: (id: string | undefined, body: Draft) => void;
}) {
  const [link, setLink] = useState("");
  const [name, setName] = useState(node?.Name ?? "");
  const [source, setSource] = useState<Fields>();
  const [fields, setFields] = useState<Fields>();
  const [credential, setCredential] = useState("");
  const [error, setError] = useState("");
  useEffect(() => {
    setError("");
    setFields(undefined);
    setSource(undefined);
    setCredential("");
    if (!link && !node) {
      setFields({ Protocol: "vless", Address: "", Port: 443, Method: "", Params: { type: "tcp", security: "tls" } });
      return;
    }
    let current = true;
    const timer = setTimeout(async () => {
      try {
        const info = link
          ? await api<NodeInfo & { Fields: Fields }>("/nodes/parse", { Link: link })
          : { Name: node!.Name, Fields: await api<Fields>(`/nodes/${node!.ID}`) };
        if (!current) return;
        setSource(info.Fields);
        setFields(info.Fields);
        if (!node) setName(info.Name);
      } catch (err) {
        if (current) setError((err as Error).message);
      }
    }, link ? 300 : 0);
    return () => { current = false; clearTimeout(timer); };
  }, [link, node]);
  const params = fields?.Params ?? {};
  const canReuse = !!source && source.Protocol === fields?.Protocol;
  function param(key: string, value: string) {
    if (!fields) return;
    const next = { ...params, [key]: value };
    if (key === "type") {
      for (const field of ["path", "host", "mode", "serviceName", "authority"]) delete next[field];
      if (value === "ws" && next.security === "reality") next.security = "tls";
    }
    if (next.security !== "reality") {
      for (const field of ["pbk", "sid", "spx"]) delete next[field];
    }
    if (next.security !== "tls") delete next.alpn;
    if (next.security === "none") {
      delete next.sni;
      delete next.fp;
    }
    if (next.type !== "tcp" || next.security === "none") delete next.flow;
    setFields({ ...fields, Params: next });
  }
  function text(key: string, label: string, placeholder = "", required = false) {
    return (
      <Field label={label}>
        <Input value={params[key] ?? ""} placeholder={placeholder} required={required} spellCheck={false}
          onChange={(event) => param(key, event.target.value)} />
      </Field>
    );
  }
  function select(key: string, label: string, options: string[]) {
    return (
      <Field label={label}>
        <select value={params[key] ?? ""} onChange={(event) => param(key, event.target.value)}>
          {options.map((value) => <option key={value} value={value}>{value || "默认"}</option>)}
        </select>
      </Field>
    );
  }
  return (
    <Modal title={node ? "编辑 Xray 节点" : "添加 Xray 节点"} close={close} wide>
      <form className="space-y-4" onSubmit={(event) => {
        event.preventDefault();
        event.stopPropagation();
        if (!fields || busy) return;
        const draft = { Name: name.trim(), Link: link, Credential: credential, Fields: fields !== source || credential ? fields : undefined };
        if ((event.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "test") test(node?.ID, draft);
        else save(node?.ID, draft);
      }}>
        <Field label="从分享链接导入（可选）">
          <Input type="password" autoComplete="new-password" value={link} onChange={(event) => setLink(event.target.value.trim())} placeholder="粘贴链接自动填入下方属性，或直接手动填写" />
        </Field>
        {error && <p role="alert">{error}</p>}
        {!fields && !error && <small>正在读取节点属性…</small>}
        {fields && <fieldset disabled={busy} className="grid gap-4 md:grid-cols-2">
          <Field label="节点名称">
            <Input value={name} onChange={(event) => setName(event.target.value)} placeholder="留空使用节点地址" />
          </Field>
          <Field label="协议">
            <select value={fields.Protocol} onChange={(event) => {
              const protocol = event.target.value as Fields["Protocol"];
              setCredential("");
              setFields({ ...fields, Protocol: protocol, Method: protocol === "ss" ? "aes-256-gcm" : "",
                Params: protocol === "ss" ? {} : { type: "tcp", security: "tls" } });
            }}>
              <option value="vless">VLESS</option><option value="vmess">VMess</option>
              <option value="trojan">Trojan</option><option value="ss">Shadowsocks</option>
            </select>
          </Field>
          <Field label="服务器地址">
            <Input required value={fields.Address} spellCheck={false} placeholder="域名、IPv4 或 IPv6" onChange={(event) => setFields({ ...fields, Address: event.target.value })} />
          </Field>
          <Field label="端口">
            <Input required type="number" min={1} max={65535} value={fields.Port || ""} onChange={(event) => setFields({ ...fields, Port: Number(event.target.value) })} />
          </Field>
          <Field label={fields.Protocol === "vless" || fields.Protocol === "vmess" ? "UUID / 用户 ID" : "密码"}>
            <Input type="password" autoComplete="new-password" required={!canReuse} value={credential} onChange={(event) => setCredential(event.target.value)} placeholder={canReuse ? "留空保留原凭据" : "请输入凭据"} />
          </Field>
          {fields.Protocol === "ss" ? (
            <Field label="加密方式">
              <Input required value={fields.Method} onChange={(event) => setFields({ ...fields, Method: event.target.value })} />
            </Field>
          ) : <>
            {fields.Protocol === "vmess" && text("scy", "加密方式", "auto")}
            {select("type", "传输方式", ["tcp", "ws", "grpc", "xhttp"])}
            {select("security", "传输安全", params.type === "ws" ? ["none", "tls"] : ["none", "tls", "reality"])}
            {fields.Protocol === "vless" && params.type === "tcp" && params.security !== "none" && select("flow", "流控 Flow", ["", "xtls-rprx-vision"])}
            {(params.type === "ws" || params.type === "xhttp") && <>
              {text("host", "Host")}{text("path", "路径 Path", "/")}
            </>}
            {params.type === "xhttp" && select("mode", "XHTTP 模式", ["", "auto", "packet-up", "stream-up", "stream-one"])}
            {params.type === "grpc" && <>
              {text("serviceName", "服务名 Service Name")}{text("authority", "Authority")}
              {select("mode", "gRPC 模式", ["", "gun", "multi"])}
            </>}
            {params.security !== "none" && <>
              {text("sni", "服务器名称 SNI", "example.com", params.security === "reality")}
              {text("fp", "浏览器指纹", params.security === "reality" ? "chrome" : "默认")}
            </>}
            {params.security === "tls" && text("alpn", "ALPN", "h2,http/1.1")}
            {params.security === "reality" && <>
              {text("pbk", "REALITY 公钥", "", true)}{text("sid", "Short ID")}{text("spx", "SpiderX", "/")}
            </>}
          </>}
        </fieldset>}
        <div className="flex gap-2 justify-end">
          <Button type="submit" value="test" variant="outline" disabled={busy || !fields}>测试连接</Button>
          <Button type="button" variant="ghost" disabled={busy} onClick={close}>取消</Button>
          <Button type="submit" disabled={busy || !fields}>{busy ? "处理中…" : "保存节点"}</Button>
        </div>
      </form>
    </Modal>
  );
}
