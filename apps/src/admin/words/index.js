// The admin host's words, and those of the host's checks, which are the panel's own.
import checks from './checks.js';
import en from './en.js';
import es from './es.js';
import ja from './ja.js';
import ko from './ko.js';
import ptBR from './pt-BR.js';
import zhCN from './zh-CN.js';

const own = { en, es, ja, ko, 'pt-BR': ptBR, 'zh-CN': zhCN };
export default Object.fromEntries(Object.entries(own).map(([lang, words]) => [lang, { ...checks[lang], ...words }]));
