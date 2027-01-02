package auth

// WHO THE ADMIN HOST TAKES — an administrator or an operator, whose second
// factor was enrolled, or vouched for, at a terminal of the host. A session
// there can change the server, and a factor that could be first enrolled in a
// browser would be the phone of whoever has the passphrase. A session is of the
// factor it signed in with, as it was then: both are looked at again at every
// call, so a factor that was dropped, enrolled again or vouched for ends the
// sessions of before, whether or not anything else did.
//
// Decision: docs/decisions/auth.md#the-admin-hosts-second-factor

// Refuses is why u may not use a kind of host, "" when they may. It is for
// the audit log: a caller is told of a failed sign-in and no more.
func Refuses(host string, u User) string {
	switch {
	case host != HostAdmin:
		return ""
	case u.Role != RoleAdmin && u.Role != RoleOperator:
		return "the role"
	case !u.TOTP:
		return "no second factor"
	case u.TOTPBy != TOTPTerminal:
		return "the second factor was not enrolled at a terminal"
	}
	return ""
}

// Admits reports whether s is still a session of u, as u is now.
func (s Session) Admits(u User) bool {
	switch {
	case u.DisabledAt != 0, Refuses(s.Host, u) != "":
		return false
	case s.Host == HostAdmin:
		return s.TOTPGen != 0 && s.TOTPGen == u.TOTPGen // 0 is no proof, whatever the user holds
	}
	return true
}

// VerifiedGen is the generation a sign-in of u verified a code of: 0 without a
// second factor.
func (u User) VerifiedGen() int64 {
	if !u.TOTP {
		return 0
	}
	return u.TOTPGen
}
