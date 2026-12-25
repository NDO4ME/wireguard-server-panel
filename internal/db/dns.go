package db

import "github.com/ndo4me/wireguard-server-panel/pkg/dnsserver"

// DNSRules returns all rules ordered by domain.
func (d *Database) DNSRules() ([]dnsserver.Rule, error) {
	return d.queryRules("SELECT id, domain, action, upstream FROM dns_rules ORDER BY domain")
}

// DNSRulePage returns up to limit rules of one action ("" for all) whose domain
// contains search, and how many match in total.
func (d *Database) DNSRulePage(search, action string, limit int) ([]dnsserver.Rule, int, error) {
	const where = " WHERE (? = '' OR instr(domain, ?) > 0) AND (? = '' OR action = ?)"
	var n int
	if err := d.conn.QueryRow("SELECT COUNT(*) FROM dns_rules"+where, search, search, action, action).Scan(&n); err != nil {
		return nil, 0, err
	}
	rules, err := d.queryRules("SELECT id, domain, action, upstream FROM dns_rules"+where+" ORDER BY domain LIMIT ?",
		search, search, action, action, limit)
	return rules, n, err
}

// DNSRuleCounts returns the number of rules per action.
func (d *Database) DNSRuleCounts() (map[string]int, error) {
	rows, err := d.conn.Query("SELECT action, COUNT(*) FROM dns_rules GROUP BY action")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var a string
		var n int
		if err := rows.Scan(&a, &n); err != nil {
			return nil, err
		}
		out[a] = n
	}
	return out, rows.Err()
}

func (d *Database) queryRules(query string, args ...any) ([]dnsserver.Rule, error) {
	rows, err := d.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []dnsserver.Rule{}
	for rows.Next() {
		var r dnsserver.Rule
		if err := rows.Scan(&r.ID, &r.Domain, &r.Action, &r.Target); err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// DNSRuleExists reports whether a rule for domain is stored.
func (d *Database) DNSRuleExists(domain string) (bool, error) {
	var n int
	err := d.conn.QueryRow("SELECT COUNT(*) FROM dns_rules WHERE domain = ?", domain).Scan(&n)
	return n > 0, err
}

// DNSRuleCount returns the number of stored rules.
func (d *Database) DNSRuleCount() (int, error) {
	var n int
	err := d.conn.QueryRow("SELECT COUNT(*) FROM dns_rules").Scan(&n)
	return n, err
}

// SaveDNSRule adds a rule or replaces the one for the same domain.
func (d *Database) SaveDNSRule(r dnsserver.Rule) error {
	_, err := d.conn.Exec(`INSERT INTO dns_rules (domain, action, upstream) VALUES (?, ?, ?)
		ON CONFLICT(domain) DO UPDATE SET action = excluded.action, upstream = excluded.upstream`,
		r.Domain, r.Action, r.Target)
	return err
}

// ImportDNSRules adds domains in one transaction. Existing rules are kept, and
// at most room new rules are added; dropped counts those left out for lack of room.
func (d *Database) ImportDNSRules(domains []string, action string, room int) (added, dropped int, err error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("INSERT INTO dns_rules (domain, action) VALUES (?, ?) ON CONFLICT(domain) DO NOTHING")
	if err != nil {
		return 0, 0, err
	}
	defer stmt.Close()
	for i, dom := range domains {
		if added >= room {
			dropped = len(domains) - i
			break
		}
		res, err := stmt.Exec(dom, action)
		if err != nil {
			return 0, 0, err
		}
		n, _ := res.RowsAffected()
		added += int(n)
	}
	return added, dropped, tx.Commit()
}

// DeleteDNSRule removes one rule.
func (d *Database) DeleteDNSRule(id int64) error {
	_, err := d.conn.Exec("DELETE FROM dns_rules WHERE id = ?", id)
	return err
}

// DeleteDNSRulesByAction removes every rule with the given action.
func (d *Database) DeleteDNSRulesByAction(action string) error {
	_, err := d.conn.Exec("DELETE FROM dns_rules WHERE action = ?", action)
	return err
}
