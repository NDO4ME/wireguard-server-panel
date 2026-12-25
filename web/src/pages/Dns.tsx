import { useState, useEffect, useCallback, useRef, type FormEvent } from 'react'
import { api } from '../api/client'
import type { DnsAction, DnsQuery, DnsState } from '../api/client'
import Layout from '../components/Layout'
import Modal from '../components/Modal'
import { Icon } from '../components/Icon'

const BADGE: Record<string, string> = {
  block: 'badge failed',
  blocked: 'badge failed',
  allow: 'badge success',
  forward: 'badge info',
  forwarded: 'badge success',
  failed: 'badge warning',
}

export default function DnsPage({ onLogout }: { onLogout: () => void }) {
  const [dns, setDns] = useState<DnsState | null>(null)
  const [queries, setQueries] = useState<DnsQuery[]>([])
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [search, setSearch] = useState('')
  const [upstreams, setUpstreams] = useState<string | null>(null) // null: not edited
  const [domain, setDomain] = useState('')
  const [action, setAction] = useState<DnsAction>('block')
  const [upstream, setUpstream] = useState('')
  const [importing, setImporting] = useState(false)
  const [listText, setListText] = useState('')
  const [listAction, setListAction] = useState<DnsAction>('block')
  const [clearing, setClearing] = useState(false)

  const [filter, setFilter] = useState('') // search, after typing pauses
  const seq = useRef(0)

  useEffect(() => {
    const t = window.setTimeout(() => setFilter(search), 300)
    return () => window.clearTimeout(t)
  }, [search])

  const load = useCallback(async () => {
    const mine = ++seq.current
    try {
      const state = await api.getDns(filter)
      const recent = state.log_queries ? await api.getDnsQueries() : []
      if (mine !== seq.current) return // a newer request is on its way
      setDns(state)
      setQueries(recent)
    } catch (err) {
      console.error('Failed to load DNS server:', err)
      setError('Could not load the DNS server settings.')
    } finally {
      setLoaded(true)
    }
  }, [filter])

  useEffect(() => {
    load()
    const t = window.setInterval(() => { if (!document.hidden) load() }, 10000)
    return () => window.clearInterval(t)
  }, [load])

  const run = async (fn: () => Promise<unknown>) => {
    setError(null)
    setNotice(null)
    setBusy(true)
    try {
      await fn()
      await load()
      return true
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Request failed')
      return false
    } finally {
      setBusy(false)
    }
  }

  const addRule = async (e: FormEvent) => {
    e.preventDefault()
    if (await run(() => api.saveDnsRule(domain, action, action === 'forward' ? upstream : ''))) {
      setDomain('')
      setUpstream('')
    }
  }

  const saveUpstreams = async (e: FormEvent) => {
    e.preventDefault()
    if (upstreams !== null && (await run(() => api.updateDns({ upstreams })))) setUpstreams(null)
  }

  const importList = async () => {
    const ok = await run(async () => {
      const r = await api.importDnsRules(listAction, listText)
      setNotice(`${r.added} domains added, ${r.existing} already had a rule, ${r.skipped} lines skipped${r.over_limit ? `, ${r.over_limit} left out (rule limit)` : ''}.`)
    })
    if (ok) {
      setImporting(false)
      setListText('')
    }
  }

  const alert = (kind: 'msg-err' | 'msg-ok', text: string, close: () => void) => (
    <div className={`msg ${kind}`} role={kind === 'msg-err' ? 'alert' : 'status'}>
      <Icon name={kind === 'msg-err' ? 'x-circle' : 'check-circle'} />
      <div className="msg-body">{text}</div>
      <button type="button" className="btn btn-ghost btn-icon btn-sm msg-close" aria-label="Dismiss" onClick={close}><Icon name="x" /></button>
    </div>
  )

  return (
    <Layout onLogout={onLogout}>
      {error && !importing && alert('msg-err', error, () => setError(null))}
      {notice && alert('msg-ok', notice, () => setNotice(null))}

      {!loaded ? (
        <div className="empty-state"><Icon name="refresh" />Loading…</div>
      ) : dns && (
        <>
          <div className="vitals">
            <section className="vital" aria-label="DNS server state">
              <div className="vital-h"><span className="vital-t"><Icon name="globe" />Server</span></div>
              <div className="vital-v">
                <span className={dns.stats.listening ? 'badge success' : dns.enabled ? 'badge failed' : 'badge'}>
                  {dns.stats.listening ? 'running' : dns.enabled ? 'not running' : 'off'}
                </span>
              </div>
              <div className="vital-s">{dns.server_ip}:53, VPN clients only</div>
            </section>
            <section className="vital" aria-label="Queries">
              <div className="vital-h"><span className="vital-t"><Icon name="activity" />Queries</span></div>
              <div className="vital-v">{dns.stats.total.toLocaleString()}</div>
              <div className="vital-s">since the last start · {dns.stats.failed} failed</div>
            </section>
            <section className="vital" aria-label="Blocked queries">
              <div className="vital-h"><span className="vital-t"><Icon name="ban" />Blocked</span></div>
              <div className="vital-v">{dns.stats.blocked.toLocaleString()}</div>
              <div className="vital-s">{dns.rules_total.toLocaleString()} rules</div>
            </section>
          </div>

          {dns.enabled && dns.stats.error && (
            <div className="msg msg-warn"><Icon name="alert" /><div className="msg-body">Cannot listen yet, retrying: {dns.stats.error}</div></div>
          )}

          <div className="cols cols-2">
            <section className="panel">
              <header className="panel-h"><h2><Icon name="sliders" />Server settings</h2></header>
              <div className="panel-b">
                <label className="check">
                  <input type="checkbox" checked={dns.enabled} disabled={busy} onChange={e => run(() => api.updateDns({ enabled: e.target.checked }))} />
                  <span>Enable the DNS server<span className="hint">Answers on {dns.server_ip} for clients connected to the VPN. Devices set up with this DNS stop resolving names if you turn it off.</span></span>
                </label>
                <label className="check">
                  <input type="checkbox" checked={dns.log_queries} disabled={busy} onChange={e => run(() => api.updateDns({ log_queries: e.target.checked }))} />
                  <span>Show recent queries<span className="hint">The last 200, kept in memory only and never written to disk.</span></span>
                </label>
                <form onSubmit={saveUpstreams} className="mt">
                  <label className="field">
                    <span>Upstream servers</span>
                    <input type="text" value={upstreams ?? dns.upstreams} onChange={e => setUpstreams(e.target.value)} />
                    <span className="hint">Where allowed queries are sent. Up to four IP addresses, tried in order.</span>
                  </label>
                  <div className="form-actions">
                    <button type="submit" className="btn" disabled={busy || upstreams === null}>Save upstreams</button>
                  </div>
                </form>
              </div>
            </section>

            <section className="panel">
              <header className="panel-h">
                <h2><Icon name="users" />Clients</h2>
                <div className="panel-tools"><span className={dns.used_by_new ? 'badge success' : 'badge'}>{dns.used_by_new ? 'using this server' : 'not using it'}</span></div>
              </header>
              <div className="panel-b">
                <dl className="props">
                  <dt>Client DNS</dt><dd className="mono">{dns.client_dns || 'none'}</dd>
                  <dt>This server</dt><dd className="mono">{dns.server_ip}</dd>
                </dl>
                {!dns.routed && (
                  <div className="msg msg-warn compact"><Icon name="alert" /><div className="msg-body">AllowedIPs in Settings does not include {dns.server_ip}, so clients cannot reach this server.</div></div>
                )}
                <p className="hint">Rules apply to clients whose configuration uses this address as DNS. After changing it, download the configuration or scan the QR code again on each device.</p>
                {!dns.used_by_new && (
                  <div className="form-actions">
                    <button type="button" className="btn btn-primary" disabled={busy || !dns.routed} onClick={() => run(() => api.useDnsForClients())}>
                      <Icon name="check" />Use as client DNS
                    </button>
                  </div>
                )}
              </div>
            </section>
          </div>

          <section className="panel">
            <header className="panel-h">
              <h2><Icon name="shield" />Domain rules</h2>
              <div className="panel-tools">
                <button type="button" className="btn btn-sm" onClick={() => setImporting(true)}><Icon name="upload" />Import list</button>
              </div>
            </header>
            <div className="panel-b">
              <form className="row" onSubmit={addRule}>
                <label className="field"><span>Domain</span>
                  <input type="text" value={domain} onChange={e => setDomain(e.target.value)} placeholder="ads.example.com" required />
                </label>
                <label className="field w-sm"><span>Action</span>
                  <select value={action} onChange={e => setAction(e.target.value as DnsAction)}>
                    <option value="block">Block</option>
                    <option value="allow">Allow</option>
                    <option value="forward">Forward to DNS</option>
                  </select>
                </label>
                {action === 'forward' && (
                  <label className="field w-sm"><span>DNS server</span>
                    <input type="text" value={upstream} onChange={e => setUpstream(e.target.value)} placeholder="10.0.0.2" required />
                  </label>
                )}
                <button type="submit" className="btn" disabled={busy}><Icon name="plus" />Add rule</button>
              </form>
              <p className="hint">A rule covers the domain and its subdomains; the most specific one wins. Adding a domain again replaces its rule.</p>
              <label className="field mt"><span>Search</span>
                <input type="search" value={search} onChange={e => setSearch(e.target.value)} placeholder="Filter by domain" />
              </label>
            </div>
            {dns.rules.length === 0 ? (
              <div className="empty-state">{search ? 'No matching rules.' : 'No rules yet. Every query is forwarded.'}</div>
            ) : (
              <div className="tbl-wrap">
                <table className="tbl tbl-compact">
                  <thead><tr><th>Domain</th><th>Action</th><th>DNS server</th><th /></tr></thead>
                  <tbody>
                    {dns.rules.map(r => (
                      <tr key={r.id}>
                        <td className="mono">{r.domain}</td>
                        <td><span className={BADGE[r.action]}>{r.action}</span></td>
                        <td className="mono">{r.upstream || '—'}</td>
                        <td className="actions-cell">
                          <button type="button" className="btn btn-ghost btn-icon btn-sm btn-danger" aria-label={`Delete rule for ${r.domain}`} disabled={busy} onClick={() => run(() => api.deleteDnsRule(r.id))}><Icon name="trash" /></button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            {dns.rules_total > 0 && (
              <div className="panel-f">
                <span className="hint">Showing {dns.rules.length} of {dns.rules_matched.toLocaleString()} rules.</span>
                <div className="form-actions">
                  <button type="button" className="btn btn-sm btn-danger" onClick={() => setClearing(true)}>Remove all blocked domains</button>
                </div>
              </div>
            )}
          </section>

          {dns.log_queries && (
            <section className="panel">
              <header className="panel-h"><h2><Icon name="list" />Recent queries</h2><div className="panel-tools"><span className="badge">{queries.length}</span></div></header>
              {queries.length === 0 ? (
                <div className="empty-state">No queries yet.</div>
              ) : (
                <div className="tbl-wrap">
                  <table className="tbl tbl-compact">
                    <thead><tr><th>Time</th><th>Client</th><th>Domain</th><th>Type</th><th>Result</th></tr></thead>
                    <tbody>
                      {queries.map((q, i) => (
                        <tr key={i}>
                          <td>{new Date(q.time).toLocaleTimeString()}</td>
                          <td className="mono">{q.client}</td>
                          <td className="mono">{q.name}</td>
                          <td>{q.type}</td>
                          <td><span className={BADGE[q.result]}>{q.result}</span></td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          )}
        </>
      )}

      {importing && (
        <Modal
          title="Import domain list"
          icon="upload"
          wide
          onClose={() => setImporting(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setImporting(false)}>Cancel</button>
              <button type="button" className="btn btn-primary" disabled={busy || !listText.trim()} onClick={importList}>Import</button>
            </>
          }
        >
          {error && alert('msg-err', error, () => setError(null))}
          <label className="field"><span>Action</span>
            <select value={listAction} onChange={e => setListAction(e.target.value as DnsAction)}>
              <option value="block">Block</option>
              <option value="allow">Allow</option>
            </select>
          </label>
          <label className="field"><span>Domains</span>
            <textarea rows={10} value={listText} onChange={e => setListText(e.target.value)} placeholder={'ads.example.com\n0.0.0.0 tracker.example.net\n||metrics.example.org^'} />
            <span className="hint">One per line: plain domains, hosts file or adblock format. Existing rules are kept.</span>
          </label>
        </Modal>
      )}

      {clearing && (
        <Modal
          title="Remove blocked domains"
          icon="trash"
          danger
          onClose={() => setClearing(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setClearing(false)}>Cancel</button>
              <button type="button" className="btn btn-danger-solid" disabled={busy} onClick={async () => { await run(() => api.deleteDnsRules('block')); setClearing(false) }}>Remove</button>
            </>
          }
        >
          <p>Every block rule is deleted. Allow and forward rules stay.</p>
        </Modal>
      )}
    </Layout>
  )
}
