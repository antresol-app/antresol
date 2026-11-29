// English strings of the schedule windows editor, see ../ru/schedule.ts.
import type { EnOf } from '../types'
import type ru from '../ru/schedule'

export default {
  'schedule.now': 'When Nobody Is Watching',
  'schedule.windows': 'Only at Set Hours',
  'schedule.now.short': 'When Idle',
  'schedule.windows.short': 'Set Hours',
  'schedule.window': 'Window {n}',
  'schedule.window.days': 'Days of the week',
  'schedule.window.from': 'From',
  'schedule.window.to': 'To',
  'schedule.window.add': 'Add Window',
  'schedule.window.remove': 'Remove window {n}',
  'schedule.window.noDays': 'Choose days: a window without them is not saved.',
  'schedule.window.zone': 'Server time ({timeZone})',
} satisfies EnOf<typeof ru>
