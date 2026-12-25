import { useState, useEffect, useCallback, useRef, type FormEvent } from 'react'
import { api } from '../api/client'
import type { DnsAction, DnsQuery, DnsRule, DnsState } from '../api/client'
import Layout from '../components/Layout'
import Modal from '../components/Modal'
import { Icon } from '../components/Icon'

const TYPES: Record<DnsAction, { label: string; badge: string; value?: string; placeholder: string; help: string }> = {
  block: { label: 'Block', badge: 'badge failed', placeholder: 'Not needed', help: 'The name does not resolve (NXDOMAIN).' },
  address: { label: 'A record', badge: 'badge success', value: 'IP address', placeholder: '192.168.1.10', help: 'Answers with your address. Separate several with commas; IPv6 addresses become AAAA records.' },
  forward: { label: 'Forward', badge: 'badge info', value: 'DNS server', placeholder: '10.0.0.2', help: 'Sends queries for this domain to another DNS server, for example an internal one.' },
  allow: { label: 'Allow', badge: 'badge', placeholder: 'Not needed', help: 'Exception: resolves normally even though a parent domain has a rule.' },
}
const ORDER: DnsAction[] = ['block', 'address', 'forward', 'allow']

// shownTarget hides the default port of a forward rule. Address rules are shown
// as stored: an IPv6 address may well end in ":53".
const shownTarget = (r: DnsRule) =>
  r.action === 'forward' ? (r.target ?? '').replace(/^\[(.*)\]:53$|:53$/, '$1') : r.target ?? ''

const RESULT: Record<DnsQuery['result'], string> = {
  blocked: 'badge failed',
  answered: 'badge info',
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
  const [tab, setTab] = useState<DnsAction | ''>('')
  const [domain, setDomain] = useState('')
  const [action, setAction] = useState<DnsAction>('block')
  const [target, setTarget] = useState('')
  const [editing, setEditing] = useState<string | null>(null) // domain of the rule being edited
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
      const state = await api.getDns(filter, tab)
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
  }, [filter, tab])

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

  const resetForm = () => {
    setEditing(null)
    setDomain('')
    setTarget('')
  }

  const edit = (r: DnsRule) => {
    setEditing(r.domain)
    setDomain(r.domain)
    setAction(r.action)
    setTarget(shownTarget(r))
    document.getElementById('dns-rule-form')?.scrollIntoView({ block: 'nearest' })
  }

  const saveRule = async (e: FormEvent) => {
    e.preventDefault()
    if (await run(() => api.saveDnsRule(domain, action, TYPES[action].value ? target : ''))) resetForm()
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
                <span className={dns.stats.listening ? 'badge success' : 'badge failed'}>{dns.stats.listening ? 'running' : 'restarting'}</span>
              </div>
              <div className="vital-s">{dns.server_ip}:53, VPN clients only</div>
            </section>
            <section className="vital" aria-label="Queries">
              <div className="vital-h"><span className="vital-t"><Icon name="activity" />Queries</span></div>
              <div className="vital-v">{dns.stats.total.toLocaleString()}</div>
              <div className="vital-s">since the last start · {dns.stats.failed.toLocaleString()} failed</div>
            </section>
            <section className="vital" aria-label="Blocked queries">
              <div className="vital-h"><span className="vital-t"><Icon name="ban" />Blocked</span></div>
              <div className="vital-v">{dns.stats.blocked.toLocaleString()}</div>
              <div className="vital-s">{dns.rules_total.toLocaleString()} rules</div>
            </section>
          </div>

          {dns.stats.error && (
            <div className="msg msg-warn"><Icon name="alert" /><div className="msg-body">The server is not listening yet and retries automatically: {dns.stats.error}</div></div>
          )}

          <section className="panel">
            <header className="panel-h">
              <h2><Icon name="shield" />Domain rules</h2>
              <div className="panel-tools">
                <button type="button" className="btn btn-sm" onClick={() => setImporting(true)}><Icon name="upload" />Import list</button>
              </div>
            </header>
            <div className="panel-b">
              <form id="dns-rule-form" className="dns-add" onSubmit={saveRule}>
                <label className="field"><span>Type</span>
                  <select value={action} onChange={e => { setAction(e.target.value as DnsAction); setTarget('') }}>
                    {ORDER.map(a => <option key={a} value={a}>{TYPES[a].label}</option>)}
                  </select>
                </label>
                <label className="field"><span>Domain</span>
                  <input type="text" value={domain} onChange={e => setDomain(e.target.value)} placeholder="aaa.com" readOnly={editing !== null} spellCheck={false} autoCapitalize="off" required />
                </label>
                <label className="field"><span>{TYPES[action].value ?? 'Value'}</span>
                  <input type="text" value={target} onChange={e => setTarget(e.target.value)} placeholder={TYPES[action].placeholder} disabled={!TYPES[action].value} spellCheck={false} autoCapitalize="off" required={!!TYPES[action].value} />
                </label>
                <div className="dns-add-end">
                  <button type="submit" className="btn btn-primary" disabled={busy}>
                    <Icon name={editing ? 'check' : 'plus'} />{editing ? 'Save' : 'Add rule'}
                  </button>
                  {editing && <button type="button" className="btn" onClick={resetForm}>Cancel</button>}
                </div>
              </form>
              <p className="hint">{TYPES[action].help} Rules include subdomains; the most specific one wins.</p>
              <div className="dns-bar mt">
                <div className="bk-filter" role="group" aria-label="Filter by type">
                  {(['', ...ORDER] as const).map(a => (
                    <button key={a} type="button" className={tab === a ? 'chip is-on' : 'chip'} aria-pressed={tab === a} onClick={() => setTab(a)}>
                      {a ? TYPES[a].label : 'All'} {(a ? dns.counts[a] ?? 0 : dns.rules_total).toLocaleString()}
                    </button>
                  ))}
                </div>
                <input type="search" value={search} onChange={e => setSearch(e.target.value)} placeholder="Search domain" aria-label="Search domain" />
              </div>
            </div>
            {dns.rules.length === 0 ? (
              <div className="empty-state">{search || tab ? 'No matching rules.' : 'No rules yet. Every query is forwarded.'}</div>
            ) : (
              <div className="tbl-wrap">
                <table className="tbl tbl-compact">
                  <thead><tr><th>Domain</th><th>Type</th><th>Value</th><th /></tr></thead>
                  <tbody>
                    {dns.rules.map(r => (
                      <tr key={r.id} className={editing === r.domain ? 'is-editing' : undefined}>
                        <td className="mono">{r.domain}</td>
                        <td><span className={TYPES[r.action].badge}>{TYPES[r.action].label}</span></td>
                        <td className="mono">{shownTarget(r) || '—'}</td>
                        <td className="actions-cell">
                          <button type="button" className="btn btn-ghost btn-icon btn-sm" aria-label={`Edit rule for ${r.domain}`} onClick={() => edit(r)}><Icon name="edit" /></button>
                          <button type="button" className="btn btn-ghost btn-icon btn-sm btn-danger" aria-label={`Delete rule for ${r.domain}`} disabled={busy} onClick={async () => { if (await run(() => api.deleteDnsRule(r.id)) && editing === r.domain) resetForm() }}><Icon name="trash" /></button>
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
                {tab && !!dns.counts[tab] && (
                  <div className="form-actions">
                    <button type="button" className="btn btn-sm btn-danger" onClick={() => setClearing(true)}>Remove all {TYPES[tab].label.toLowerCase()} rules</button>
                  </div>
                )}
              </div>
            )}
          </section>

          <section className="panel">
            <header className="panel-h"><h2><Icon name="sliders" />Resolver</h2></header>
            <div className="panel-b">
              <form onSubmit={saveUpstreams}>
                <div className="row">
                  <label className="field"><span>Upstream servers</span>
                    <input type="text" value={upstreams ?? dns.upstreams} onChange={e => setUpstreams(e.target.value)} />
                  </label>
                  <button type="submit" className="btn" disabled={busy || upstreams === null}>Save</button>
                </div>
                <p className="hint">Everything without a rule is sent here. Up to four IP addresses, tried in order.</p>
              </form>
              <label className="check mt">
                <input type="checkbox" checked={dns.log_queries} disabled={busy} onChange={e => run(() => api.updateDns({ log_queries: e.target.checked }))} />
                <span>Show recent queries<span className="hint">The last 200, kept in memory only and never written to disk.</span></span>
              </label>
              <p className="hint">Every client config uses {dns.server_ip} as DNS. Devices set up earlier switch over once you download their config or scan the QR code again.</p>
            </div>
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
                          <td><span className={RESULT[q.result]}>{q.result}</span></td>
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

      {clearing && tab && (
        <Modal
          title={`Remove ${TYPES[tab].label.toLowerCase()} rules`}
          icon="trash"
          danger
          onClose={() => setClearing(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setClearing(false)}>Cancel</button>
              <button type="button" className="btn btn-danger-solid" disabled={busy} onClick={async () => { await run(() => api.deleteDnsRules(tab)); setClearing(false); resetForm() }}>Remove</button>
            </>
          }
        >
          <p>All {dns?.counts[tab]?.toLocaleString()} {TYPES[tab].label.toLowerCase()} rules are deleted. Other rules stay.</p>
        </Modal>
      )}
    </Layout>
  )
}
