// THE PAGE'S WORDS, in the panel's six languages. The browser's own setting
// chooses one. A table is {key: words}; {name} in the words is a value, and
// words that change with a number are {one: …, other: …}, by what the language
// itself calls each form (Intl.PluralRules), chosen by the value n.
import common from '../words/index.js';

export const languages = ['en', 'es', 'ko', 'ja', 'pt-BR', 'zh-CN'];

/** The language to use for what the browser asks for, best first. */
export function pick(wanted) {
  for (const w of wanted ?? []) {
    const l = String(w).toLowerCase();
    const found = languages.find((x) => x.toLowerCase() === l) ?? languages.find((x) => x.split('-')[0] === l.split('-')[0]);
    if (found) return found;
  }
  return 'en';
}

export class Speech {
  #table;
  #plural;

  constructor(lang, table = common[lang]) {
    this.lang = lang;
    this.#table = table;
    this.#plural = new Intl.PluralRules(lang);
  }

  /** The same with an application's own words beside these: {en: {…}, …}. */
  with(words) {
    return new Speech(this.lang, { ...this.#table, ...words[this.lang] });
  }

  has(key) {
    return Object.hasOwn(this.#table, key);
  }

  t = (key, values = {}) => {
    let words = this.has(key) ? this.#table[key] : key;
    if (typeof words === 'object') words = words[this.#plural.select(values.n)] ?? words.other;
    return words.replace(/\{(\w+)\}/g, (all, name) => {
      const v = values[name];
      return v === undefined ? all : typeof v === 'number' ? new Intl.NumberFormat(this.lang).format(v) : String(v);
    });
  };

  /** What to say of a refusal. A code without words of its own is said in the
   *  core's, which are English. A sign-in's failure is one sentence, whatever
   *  was wrong: after a wrong try the core refuses even the right passphrase for
   *  a while, and does not say that this is why, so the sentence names both. */
  say = (e) => {
    const key = `error.${e.name}`;
    const text = this.has(key) ? this.t(key) : sentence(e.message);
    return e.wait > 0 ? `${text} ${this.t('try_again_in', { n: e.wait })}` : text;
  };

  /** A moment in seconds since 1970, as the core tells it. */
  date = (seconds) => new Intl.DateTimeFormat(this.lang, { dateStyle: 'medium', timeStyle: 'short' }).format(seconds * 1000);

  /** A size: 1,536 bytes are "1.5 KB", counted in 1024s. */
  size = (bytes) => {
    const units = ['byte', 'kilobyte', 'megabyte', 'gigabyte', 'terabyte'];
    let i = 0;
    let n = bytes;
    while (n >= 1024 && i < units.length - 1) {
      n /= 1024;
      i++;
    }
    return new Intl.NumberFormat(this.lang, { style: 'unit', unit: units[i], unitDisplay: i ? 'short' : 'long', maximumFractionDigits: n < 10 && i ? 1 : 0 }).format(n);
  };
}

function sentence(s) {
  const t = String(s || 'something went wrong');
  return t[0].toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? '' : '.');
}
