// A MEMBER'S DEVICES: what the page says of one, and how to open the drive on it.

/** The address a device is given. */
export const address = (host) => `https://${host}/`;

/** What is said of a device beside its name, in the order it is said. */
export function about(d, { t, date }, now = Date.now() / 1000) {
  return [
    !d.folder ? t('dev_all') : d.folder_name ? t('dev_only', { name: d.folder_name }) : t('dev_folder_gone'),
    t(d.write ? 'dev_writes' : 'dev_reads'),
    d.seen ? t('dev_seen', { date: date(d.seen) }) : t('dev_unseen'),
    t('dev_made', { date: date(d.made) }),
    ...(d.ends ? [t(d.ends <= now ? 'dev_ended' : 'dev_ends', { date: date(d.ends) })] : []),
  ].join(' · ');
}

/** How to open the drive, by system: the keys of the words of each step. GNOME's
 *  own app wants its own form of the address. */
export const systems = {
  linux: ['dev_linux_1', 'dev_linux_2', 'dev_sign_in'],
  mac: ['dev_mac_1', 'dev_type_address', 'dev_sign_in'],
  windows: ['dev_windows_1', 'dev_type_address', 'dev_sign_in'],
  phone: ['dev_phone_1', 'dev_type_address', 'dev_sign_in'],
};

/** The system this browser runs on, as a first guess: the device is often this one. */
export function system(agent) {
  if (/Android|iPhone|iPad/.test(agent)) return 'phone';
  if (/Macintosh/.test(agent)) return 'mac';
  return /Windows/.test(agent) ? 'windows' : 'linux';
}
