// «Управление» loads as one chunk on first visit (admins only): the library's
// sections, «Запросы», «Переезд» and «Расширения» (media servers; MigrateFull is the full
// build's part of it, loaded on its own). The sources build's own sections are another chunk
// (./full.ts).
export { Manage } from './Manage'
export { Files } from './Files'
export { Stats } from './Stats'
export { Profiles } from './Profiles'
export { Settings } from './Settings'
export { Requests } from './Requests'
export { Migrate } from './Migrate'
export { Import } from './Import'
export { Addons } from './Addons'
export { Health } from './Health'
export { ProcessingPart } from './ProcessingSettings'
export { Tasks } from './Tasks'
export { TaskPage } from './TaskPage'
export { OptimizeHistory } from './OptimizeHistory'
export { OptimizeSuggestions } from './OptimizeSuggestions'
export { VocleanQueue } from './VocleanQueue'
export { VocleanTracks } from './VocleanTracks'
