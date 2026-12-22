// English strings (pairing group: sign-in on a TV by QR code, the page /pair).
import type { EnOf } from '../types'
import type ru from '../ru/pairing'

export default {
  'pair.title': 'Sign In on a TV',
  'pair.code': 'Code on the TV screen',
  'pair.continue': 'Continue',
  'pair.device': 'Device',
  'pair.model': 'Model',
  'pair.profile': 'Profile',
  'pair.signInAs': 'Sign in on the TV as',
  'pair.self': 'Myself',
  'pair.targetAsks': 'The TV asks to sign in to “{name}”',
  'pair.hint': 'A Family profile keeps one progress for everyone on this TV.',
  'pair.hintCreate': 'Create',
  'pair.hintAskAdmin': 'Ask an administrator',
  'pair.unnamed': 'Unnamed',
  'pair.remoteTitle': 'This device is not on your home network',
  'pair.remote': 'Approve only if you are setting it up yourself.',
  'pair.approve': 'Approve Sign-In',
  'pair.deny': 'Decline',
  'pair.approvedTitle': 'Sign-in approved',
  'pair.approved': 'The TV is opening the profile “{name}”.',
  'pair.deniedTitle': 'Sign-in declined',
  'pair.denied': 'If this is your TV, it will show a new code.',
  'pair.failed': 'That did not work. Please try again.',
  'pair.another': 'Enter Another Code',
} satisfies EnOf<typeof ru>
