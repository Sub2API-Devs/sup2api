// The watch list actions shared by the inline watch actions and the watch
// list rows. Since 0.16.0 the watch list only records: an entry has no
// level, and there are no locked entries (user lists).

/** A watch list action to confirm: add, or release. */
export interface WatchAction {
  kind: 'add' | 'release'
}
