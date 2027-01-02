package app

import (
	"sort"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// TestEveryVerbHasADecision: each verb of the control socket is in this table
// with its area, whether it mutates, and whether its answer is Plain, so no
// verb lands without a decision on each (H3). A verb added later fails here
// until it is placed; one left unmarked is Sensitive, kept from the read-only
// roles.
func TestEveryVerbHasADecision(t *testing.T) {
	type d struct {
		area    string
		mutates bool
		plain   bool
	}
	want := map[string]d{
		"auth.login": {"auth", false, true}, "auth.token.login": {"auth", false, true}, "auth.status": {"auth", false, true},
		"auth.whoami": {"auth", false, true}, "auth.user.list": {"auth", false, false},
		"auth.user.add": {"auth", true, false}, "auth.user.role": {"auth", true, false}, "auth.user.reset": {"auth", true, false},
		"auth.user.disable": {"auth", true, false}, "auth.user.unlock": {"auth", true, false}, "auth.user.remove": {"auth", true, false},
		"auth.passphrase.change": {"auth", true, false}, "auth.totp.begin": {"auth", true, false}, "auth.totp.confirm": {"auth", true, false},
		"auth.totp.disable": {"auth", true, false}, "auth.totp.attest": {"auth", true, false}, "auth.token.list": {"auth", false, true}, "auth.token.create": {"auth", true, false},
		"auth.token.revoke": {"auth", true, false}, "auth.session.list": {"auth", false, true}, "auth.session.end": {"auth", true, false}, "auth.session.fresh": {"auth", true, false},

		"gate.route.list": {"gate", false, true}, "gate.route.add": {"gate", true, false}, "gate.route.update": {"gate", true, false},
		"gate.route.remove": {"gate", true, false}, "gate.domain.list": {"gate", false, true}, "gate.domain.add": {"gate", true, false},
		"gate.domain.remove": {"gate", true, false},
		"gate.forward.list":  {"gate", false, true}, "gate.forward.check": {"gate", false, true},
		"gate.forward.add": {"gate", true, false}, "gate.forward.update": {"gate", true, false}, "gate.forward.remove": {"gate", true, false},
		"gate.tunnel.agent.list": {"gate", false, true}, "gate.tunnel.agent.add": {"gate", true, false}, "gate.tunnel.agent.remove": {"gate", true, false},

		"backup.status": {"backups", false, false}, "backup.run": {"backups", true, false}, "backup.set": {"backups", true, false},
		"backup.list": {"backups", false, false}, "backup.restore.check": {"backups", false, false}, "backup.restore.apply": {"backups", true, false}, "backup.kept.remove": {"backups", true, false}, "backup.restore.leave": {"backups", true, false},
		"backup.recovery.new": {"backups", true, false}, "backup.recovery.confirm": {"backups", true, false},

		"certs.ca.set": {"certs", true, false}, "certs.cloudflare.set": {"certs", true, false}, "certs.cloudflare.clear": {"certs", true, false},
		"certs.list": {"certs", false, true},

		"sys.alive":  {"sys", false, true}, // open: answered before a login, on the control socket alone
		"sys.status": {"sys", false, true}, "sys.metrics": {"sys", false, true}, "sys.ports": {"sys", false, true}, "sys.checks": {"sys", false, true},
		"sys.prefs.get": {"sys", false, true}, "sys.prefs.set": {"sys", true, false},
		"sys.audit.list": {"sys", false, false}, "sys.logins": {"sys", false, false},
		"sys.api.get": {"sys.admin", false, true}, "sys.api.set": {"sys.admin", true, false},
		"sys.app.get": {"sys.admin", false, true}, "sys.app.set": {"sys.admin", true, false},
		"sys.update.get": {"sys.admin", false, false}, "sys.update.check": {"sys.admin", false, false}, "sys.update.set": {"sys.admin", true, false},
		"sys.news": {"sys", false, true},
		// the stacks' rows in it are for a role that reads stacks (TestTheMailRoleSeesNoStacksMemory)
		"sys.memory.history": {"sys", false, true}, "sys.memory.summary": {"sys", false, true},
		"sys.gate.restart": {"sys.admin", true, false}, "sys.gate.stop": {"sys.admin", true, false},
		"sys.firewall.get": {"sys.admin", false, true}, "sys.firewall.plan": {"sys.admin", false, true},
		"sys.firewall.allow": {"sys.admin", true, false}, "sys.firewall.revoke": {"sys.admin", true, false},
		"sys.firewall.enable": {"sys.admin", true, false}, "sys.firewall.confirm": {"sys.admin", true, false},
		"sys.firewall.disable": {"sys.admin", true, false},

		"services.available": {"services", false, true}, "services.check": {"services", false, true}, "services.list": {"services", false, true},
		"services.browse": {"services", false, false}, "services.preview": {"services", false, false}, "services.logs": {"services", false, false},
		"services.source.check": {"services", false, false},
		"services.import":       {"services", true, false}, "services.reimport": {"services", true, false}, "services.prepare": {"services", true, false},
		"services.add": {"services", true, false}, "services.apply": {"services", true, false}, "services.pull": {"services", true, false},
		"services.registry.set": {"services", true, false}, "services.registry.list": {"services", false, false}, "services.registry.remove": {"services", true, false},
		"services.deploy": {"services.deploy", true, true}, "services.deploy.get": {"services.deploy", false, true}, "services.deploy.resolve": {"services", true, false},
		"services.start": {"services", true, false}, "services.stop": {"services", true, false}, "services.restart": {"services", true, false},
		"services.remove": {"services", true, false},

		"mail.status": {"mail", false, true}, "mail.records": {"mail", false, true}, "mail.domain.list": {"mail", false, true},
		"mail.account.list": {"mail", false, true}, "mail.queue": {"mail", false, false}, "mail.setup": {"mail.admin", true, false}, "mail.setup.apply": {"mail.admin", true, false}, "mail.ports.open": {"mail.admin", true, false}, "mail.remove": {"mail.admin", true, false},
		"mail.domain.add": {"mail", true, false}, "mail.domain.remove": {"mail", true, false}, "mail.records.takeover": {"mail", true, false},
		"mail.update.check": {"mail.admin", false, true}, "mail.update": {"mail.admin", true, false},
		"mail.repair.check": {"mail.admin", false, true}, "mail.repair": {"mail.admin", true, false},
		"mail.sync": {"mail", true, false}, "mail.account.add": {"mail", true, false}, "mail.account.lock": {"mail", true, false},
		"mail.apppassword.list": {"mail", false, true}, "mail.apppassword.add": {"mail", true, false},
		"mail.apppassword.keep": {"mail", true, false}, "mail.apppassword.revoke": {"mail", true, false},
		"mail.account.quota": {"mail", true, false}, "mail.account.remove": {"mail", true, false}, "mail.account.set": {"mail", true, false},
		"mail.account.join": {"mail.admin", true, false}, "mail.account.unjoin": {"mail.admin", true, false},
		"mail.account.joins": {"mail.admin", false, false}, // people's names: not the mail role's, nor a viewer's

		"site.add": {"site.admin", true, false}, "site.list": {"site.admin", false, true}, "site.remove": {"site.admin", true, false},
		"site.set": {"site.admin", true, false}, "site.get": {"site.admin", false, true}, "site.status": {"site", false, true},
		// a theme is code, and is read from the host: the administrator's alone, and never an author's token's
		"site.theme.put": {"site.admin", true, false}, "site.theme.list": {"site.admin", false, true}, "site.theme.remove": {"site.admin", true, false},
		"site.doc.put": {"site", true, false}, "site.doc.get": {"site", false, false}, "site.doc.set": {"site", true, false},
		"site.folder.add": {"site", true, false}, "site.folder.set": {"site", true, false}, "site.folder.remove": {"site", true, false},
		"site.node.list": {"site", false, true}, "site.node.move": {"site", true, false},
		"site.node.protect": {"site", true, false}, "site.node.unprotect": {"site", true, false},
		"site.doc.remove": {"site", true, false},
		"site.asset.put":  {"site", true, false}, "site.asset.list": {"site", false, false}, "site.asset.get": {"site", false, false}, "site.asset.remove": {"site", true, false},

		"drive.list": {"drive", false, false}, "drive.folder.add": {"drive", true, false}, "drive.node.rename": {"drive", true, false},
		"drive.node.move": {"drive", true, false}, "drive.node.trash": {"drive", true, false}, "drive.node.restore": {"drive", true, false},
		"drive.node.purge": {"drive", true, false}, "drive.share.set": {"drive", true, false}, "drive.share.list": {"drive", false, false},
		"drive.quota": {"drive", false, false}, "drive.upload.begin": {"drive", true, false},
		"drive.upload.get": {"drive", false, false}, "drive.upload.cancel": {"drive", true, false}, "drive.node.previous.list": {"drive", false, false}, "drive.node.previous.restore": {"drive", true, false},
		"drive.get": {"drive.admin", false, true}, "drive.set": {"drive.admin", true, false}, "drive.usage": {"drive.admin", false, true},
		"drive.bucket.get": {"drive.admin", false, true}, "drive.sweep.get": {"drive.admin", false, true}, "drive.bucket.set": {"drive.admin", true, false}, "drive.bucket.leave": {"drive.admin", true, false},
		"drive.device.add": {"drive", true, false}, "drive.device.list": {"drive", false, false}, "drive.device.revoke": {"drive", true, false},
		"drive.member.devices": {"drive.admin", false, true}, "drive.member.device.revoke": {"drive.admin", true, false},
		"drive.quota.set": {"drive.admin", true, false}, "drive.remove": {"drive.admin", true, false},
	}
	seen := map[string]bool{}
	var unplaced []string
	for _, m := range contractModules() {
		if m.Name() == "link" { // the gate's socket: Open verbs, no roles
			continue
		}
		for _, v := range m.Verbs() {
			seen[v.Verb] = true
			w, ok := want[v.Verb]
			if !ok {
				unplaced = append(unplaced, v.Verb)
				continue
			}
			got := d{v.AreaOf(), v.Mutates, v.Discloses == module.Plain}
			if got != w {
				t.Errorf("%s: (area, mutates, plain) = %v, want %v", v.Verb, got, w)
			}
		}
	}
	sort.Strings(unplaced)
	if len(unplaced) > 0 {
		t.Errorf("verbs with no decision in this table: %s", strings.Join(unplaced, ", "))
	}
	for v := range want {
		if !seen[v] {
			t.Errorf("%s is in the table and no module has it", v)
		}
	}
}

// TestWhatEachRoleReaches: the roles over the real contracts (result 1).
func TestWhatEachRoleReaches(t *testing.T) {
	c := map[string]module.Contract{}
	for _, m := range contractModules() {
		for _, v := range m.Verbs() {
			c[v.Verb] = v.Contract
		}
	}
	for _, x := range []struct {
		role auth.Role
		verb string
		want bool
	}{
		{auth.RoleViewer, "services.list", true}, {auth.RoleViewer, "services.logs", false}, {auth.RoleViewer, "services.browse", false},
		// A viewer reads a stack's own review, and has no folder of the host read for it.
		{auth.RoleViewer, "services.check", true}, {auth.RoleViewer, "services.source.check", false}, {auth.RoleOperator, "services.source.check", true},
		{auth.RoleMail, "services.source.check", false},
		{auth.RoleViewer, "sys.logins", false}, {auth.RoleViewer, "sys.audit.list", false}, {auth.RoleViewer, "gate.route.add", false},
		{auth.RoleMail, "mail.account.add", true}, {auth.RoleMail, "mail.setup", false}, {auth.RoleMail, "services.list", false},
		{auth.RoleMail, "gate.route.list", true}, {auth.RoleOperator, "services.logs", true}, {auth.RoleOperator, "certs.cloudflare.set", false},
		{auth.RoleOperator, "sys.gate.stop", false}, {auth.RoleOperator, "auth.user.add", false}, {auth.RoleOperator, "mail.setup", true},
		// Whose a mailbox is, is an administrator's and an operator's to say: never the mail role's.
		{auth.RoleOperator, "mail.account.join", true}, {auth.RoleMail, "mail.account.join", false}, {auth.RoleMail, "mail.account.unjoin", false}, {auth.RoleViewer, "mail.account.join", false},
		{auth.RoleOperator, "mail.account.joins", true}, {auth.RoleMail, "mail.account.joins", false}, {auth.RoleViewer, "mail.account.joins", false},
		{auth.RoleMail, "mail.account.list", true}, {auth.RoleViewer, "mail.account.list", true},
		{auth.RoleAdmin, "auth.user.add", true}, {auth.RoleAdmin, "sys.gate.stop", true},
		{auth.RoleViewer, "auth.passphrase.change", true}, {auth.RoleViewer, "auth.user.list", false},
		// The drive: every role has one, and changes its own; only an
		// administrator turns it on, sets a quota or removes a drive.
		{auth.RoleMember, "drive.list", true}, {auth.RoleMember, "drive.folder.add", true}, {auth.RoleMember, "drive.node.purge", true},
		{auth.RoleViewer, "drive.share.set", true}, {auth.RoleMail, "drive.quota", true}, {auth.RoleOperator, "drive.node.move", true},
		{auth.RoleMember, "drive.set", false}, {auth.RoleMember, "drive.get", false}, {auth.RoleMember, "drive.usage", false},
		{auth.RoleMember, "drive.device.add", true}, {auth.RoleMember, "drive.member.devices", false}, {auth.RoleOperator, "drive.member.device.revoke", false},
		{auth.RoleAdmin, "drive.member.device.revoke", true},
		{auth.RoleViewer, "drive.usage", false}, {auth.RoleOperator, "drive.quota.set", false}, {auth.RoleOperator, "drive.remove", false},
		{auth.RoleAdmin, "drive.set", true}, {auth.RoleAdmin, "drive.remove", true}, {auth.RoleAdmin, "drive.list", true},
	} {
		if got := auth.Allows(x.role, c[x.verb]); got != x.want {
			t.Errorf("%s calling %s: %v, want %v", x.role, x.verb, got, x.want)
		}
	}
}
