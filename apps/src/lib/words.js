// What the page says of a refusal. The core's own words are kept for what is
// not named here; a sign-in's failure is one sentence, whatever was wrong.
const words = {
  'auth.bad_login': 'That name, passphrase or code is not right.',
  'app.not_allowed': 'This address may not use this page.',
  'auth.busy': 'Others are signing in right now.',
  'app.login_rate': 'Too many tries from this address.',
  'api.rate': 'Too many requests from this address.',
  'app.no_answer': 'The server did not answer. Check your connection.',
};

export function say(e) {
  const text = words[e.name] ?? sentence(e.message);
  return e.wait > 0 ? `${text} Try again in ${e.wait === 1 ? 'a second' : `${e.wait} seconds`}.` : text;
}

function sentence(s) {
  const t = String(s || 'something went wrong');
  return t[0].toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? '' : '.');
}
