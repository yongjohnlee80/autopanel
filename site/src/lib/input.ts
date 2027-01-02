// What the core gives a build (core/site/build.go): the configuration, the
// index of public folders and documents at the paths the core chose, and the
// fragments the renderer made of each document's body. Read once, at build
// time; nothing here reaches the network.
import { readFileSync, existsSync } from 'node:fs';
import { join } from 'node:path';

const contentDir = process.env.SITE_CONTENT ?? '/input';
const fragmentsDir = process.env.SITE_FRAGMENTS ?? '/tmp/fragments';

export interface NavLink { label: string; to: string }
export interface Look { accent?: string; background?: string; text?: string; font?: string; width?: string; logo?: string }
export interface Config {
  title: string; tagline?: string; language: string; theme: 'journal' | 'docs';
  home: string; nav?: NavLink[]; footer?: string; look: Look;
}
export interface InputFolder { path: string; title?: string; order?: number; page: string }
export interface InputDoc {
  slug: string; path: string; folder: string; format: 'md' | 'xmd' | 'html'; order?: number;
  active?: boolean; meta?: Record<string, unknown>; source: string; dir: string; page: string; mermaid?: boolean;
}
export interface BuildInput { build: number; host: string; held?: boolean; base?: string; search?: string; folders: InputFolder[]; docs: InputDoc[] }

function readJSON<T>(name: string): T {
  return JSON.parse(readFileSync(join(contentDir, name), 'utf8')) as T;
}

export const config: Config = readJSON<Config>('site.json');
export const input: BuildInput = readJSON<BuildInput>('build.json');

// The kit's look that the configuration's theme has: a theme of the owner's has
// the journal's, unless its layouts ask Base for another.
export type KitLook = 'journal' | 'docs';
export const kitLook: KitLook = config.theme === 'docs' ? 'docs' : 'journal';

// A node, as the pages show it.
export interface Entry { kind: 'folder' | 'doc'; path: string; title: string; order: number; date?: string; summary?: string }

function metaString(m: Record<string, unknown> | undefined, key: string): string | undefined {
  const v = m?.[key];
  return typeof v === 'string' && v.length <= 300 ? v : undefined;
}

export function docTitle(d: InputDoc): string {
  return metaString(d.meta, 'title') ?? d.slug;
}

export function entryOfDoc(d: InputDoc): Entry {
  return { kind: 'doc', path: d.path, title: docTitle(d), order: d.order ?? 0,
    date: metaString(d.meta, 'date'), summary: metaString(d.meta, 'summary') };
}

export function entryOfFolder(f: InputFolder): Entry {
  return { kind: 'folder', path: f.path, title: f.title || f.path.split('/').pop() || f.path, order: f.order ?? 0 };
}

function parentOf(path: string): string {
  const i = path.lastIndexOf('/');
  return i < 0 ? '' : path.slice(0, i);
}

// children are a folder's public folders and documents, in their order.
export function children(folder: string): Entry[] {
  const out: Entry[] = [
    ...input.folders.filter((f) => parentOf(f.path) === folder).map(entryOfFolder),
    ...input.docs.filter((d) => d.folder === folder).map(entryOfDoc),
  ];
  return out.sort((a, b) => a.order - b.order || a.title.localeCompare(b.title));
}

// latest are the documents with a date, newest first.
export function latest(n: number): Entry[] {
  return input.docs.map(entryOfDoc).filter((e) => e.date)
    .sort((a, b) => (b.date ?? '').localeCompare(a.date ?? '')).slice(0, n);
}

// fragment is a document's body as the renderer made it; the output check
// reads the page it ends up in.
// The kit's scripts, which the binary writes into the output, and Mermaid's
// theme: loaded only on a page the core says draws a diagram.
export interface KitIndex { scripts: { path: string; integrity: string }[]; mermaidTheme: string; search?: { path: string; integrity: string }; index?: string }
const kitFile = join(fragmentsDir, '_kit.json');
export const kit: KitIndex = existsSync(kitFile)
  ? (JSON.parse(readFileSync(kitFile, 'utf8')) as KitIndex)
  : { scripts: [], mermaidTheme: 'default' };

export function fragment(d: InputDoc): string {
  const f = join(fragmentsDir, d.path + '.html');
  return existsSync(f) ? readFileSync(f, 'utf8') : '';
}

// What a document links to and what links to it, among this build's documents
// (the renderer's app/sitelinks.go). The rest of a long list is counted, and
// picture is the same drawn, as SVG. A document with neither has none.
export interface Links { to: Entry[]; toMore: number; from: Entry[]; fromMore: number; picture: string }
interface DocLinks { links?: string[]; linksMore?: number; backlinks?: string[]; backlinksMore?: number; picture?: string }
const linksFile = join(fragmentsDir, '_links.json');
const linked: Record<string, DocLinks> = existsSync(linksFile) ? JSON.parse(readFileSync(linksFile, 'utf8')) : {};
const byPath = new Map(input.docs.map((d) => [d.path, d]));
const entries = (paths: string[] = []): Entry[] => paths.flatMap((p) => byPath.get(p) ?? []).map(entryOfDoc);

export function links(d: InputDoc): Links | undefined {
  const l = Object.hasOwn(linked, d.path) ? linked[d.path] : undefined;
  return l && { to: entries(l.links), toMore: l.linksMore ?? 0, from: entries(l.backlinks), fromMore: l.backlinksMore ?? 0, picture: l.picture ?? '' };
}

// held: the build is one held document's, alone. Its page is the output's
// root, everything it loads is under base, and a link to the site goes to
// the site's own host by its full address: the page may be read on another.
export const held: boolean = input.held === true;
export const base: string = input.base ?? '';

// own is the address of one of this build's own files (a stylesheet, a kit
// script), under the base.
export function own(path: string): string {
	return base + path;
}

export function href(path: string): string {
  const to = path === '' ? '/' : '/' + path + '/';
  return held ? 'https://' + input.host + to : to;
}

// siteLink is an address the configuration names (a navigation link): a path
// of the site is the site's host's when the page is held.
export function siteLink(to: string): string {
  return held && to.startsWith('/') && !to.startsWith('//') ? 'https://' + input.host + to : to;
}

export function absolute(path: string): string {
  return 'https://' + input.host + href(path);
}

// The search page's path, "" for a site that has none (no public document), and
// the file that its script reads.
export const searchPath: string = input.search ?? '';
export const searchIndex: string = kit.index ?? '';

// The few words the kit says itself, in the configuration's language.
export interface Words { search: string; searchFor: string; searchNone: string; searchFound: string; searchFailed: string; searchNoScript: string; searchLeft: string; searchCut: string; linksTo: string; linkedFrom: string; linksMore: string }
const spoken: Record<string, Words> = {
  en: { search: 'Search', searchFor: 'Words to look for', searchNone: 'No document holds all of these words.', searchFound: 'Shown: %1 of %2',
    searchFailed: 'The search could not be loaded. Try again in a moment.', searchNoScript: 'Searching needs JavaScript, which is turned off in this browser.',
    searchLeft: 'Documents not searched, as the site has too many: %1.', searchCut: 'Of a long document, only the beginning is searched.',
    linksTo: 'Links to', linkedFrom: 'Linked from', linksMore: 'and %1 more' },
  ko: { search: '검색', searchFor: '찾을 단어', searchNone: '이 단어가 모두 들어 있는 문서가 없습니다.', searchFound: '%2건 중 %1건 표시',
    searchFailed: '검색을 불러오지 못했습니다. 잠시 후 다시 시도하세요.', searchNoScript: '검색에는 JavaScript가 필요하지만 이 브라우저에서는 꺼져 있습니다.',
    searchLeft: '문서가 너무 많아 검색하지 않은 문서: %1건.', searchCut: '긴 문서는 앞부분만 검색합니다.',
    linksTo: '이 문서가 링크하는 문서', linkedFrom: '이 문서를 링크하는 문서', linksMore: '외 %1건' },
  es: { search: 'Buscar', searchFor: 'Palabras que buscar', searchNone: 'Ningún documento contiene todas estas palabras.', searchFound: 'Se muestran %1 de %2',
    searchFailed: 'No se pudo cargar la búsqueda. Inténtelo de nuevo en un momento.', searchNoScript: 'La búsqueda necesita JavaScript, que está desactivado en este navegador.',
    searchLeft: 'Sin buscar, porque el sitio tiene demasiados: %1.', searchCut: 'De un documento largo solo se busca en el principio.',
    linksTo: 'Enlaza a', linkedFrom: 'Enlazado desde', linksMore: 'y %1 más' },
  zh: { search: '搜索', searchFor: '要查找的词', searchNone: '没有文档包含所有这些词。', searchFound: '显示 %1 / %2',
    searchFailed: '无法加载搜索。请稍后再试。', searchNoScript: '搜索需要 JavaScript，而此浏览器已将其关闭。',
    searchLeft: '因文档过多而未搜索：%1 篇。', searchCut: '较长的文档只搜索开头部分。',
    linksTo: '链接到', linkedFrom: '被以下文档链接', linksMore: '另有 %1 篇' },
  ja: { search: '検索', searchFor: '探す言葉', searchNone: 'これらの言葉をすべて含む文書はありません。', searchFound: '%2 件中 %1 件を表示',
    searchFailed: '検索を読み込めませんでした。しばらくしてからもう一度お試しください。', searchNoScript: '検索には JavaScript が必要ですが、このブラウザーでは無効になっています。',
    searchLeft: '文書が多すぎるため検索していない文書: %1 件。', searchCut: '長い文書は最初の部分だけを検索します。',
    linksTo: 'リンク先', linkedFrom: 'リンク元', linksMore: 'ほか %1 件' },
  pt: { search: 'Buscar', searchFor: 'Palavras a procurar', searchNone: 'Nenhum documento contém todas estas palavras.', searchFound: 'Mostrando %1 de %2',
    searchFailed: 'Não foi possível carregar a busca. Tente de novo em instantes.', searchNoScript: 'A busca precisa de JavaScript, que está desativado neste navegador.',
    searchLeft: 'Não pesquisados, porque o site tem documentos demais: %1.', searchCut: 'De um documento longo, só o começo é pesquisado.',
    linksTo: 'Links para', linkedFrom: 'Referenciado por', linksMore: 'e mais %1' },
};
export const words: Words = spoken[(config.language ?? 'en').toLowerCase().split(/[-_]/)[0]] ?? spoken.en;
