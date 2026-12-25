package db

import "github.com/ndo4me/wireguard-server-panel/pkg/dnsserver"

// DNSRules returns all rules ordered by domain.
func (d *Database) DNSRules() ([]dnsserver.Rule, error) {
	rows, err := d.conn.Query("SELECT id, domain, action, upstream FROM dns_rules ORDER BY domain")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []dnsserver.Rule{}
	for rows.Next() {
		var r dnsserver.Rule
		if err := rows.Scan(&r.ID, &r.Domain, &r.Action, &r.Upstream); err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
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
		r.Domain, r.Action, r.Upstream)
	return err
}

// ImportDNSRules adds domains in one transaction. Existing rules are kept, and
// at most room new rules are added.
func (d *Database) ImportDNSRules(domains []string, action string, room int) (int, error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("INSERT INTO dns_rules (domain, action) VALUES (?, ?) ON CONFLICT(domain) DO NOTHING")
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	added := 0
	for _, dom := range domains {
		if added >= room {
			break
		}
		res, err := stmt.Exec(dom, action)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		added += int(n)
	}
	return added, tx.Commit()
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
