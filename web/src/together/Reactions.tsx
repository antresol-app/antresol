// The reactions that rise at the left edge, on every screen, for two seconds: a column, the newest at the bottom and the
// older ones fainter above it, clear of the bar of controls. Nothing in them is touched.
import type { FloatingReaction } from './engine'
import styles from './Reactions.module.css'

/** How many stand at once; the older ones have already faded. */
const SHOWN = 4

export function Reactions({ reactions }: { reactions: FloatingReaction[] }) {
  return (
    <div className={styles.stack} aria-hidden data-testid="together-reactions">
      {reactions.slice(-SHOWN).map((r) => (
        <span key={r.key} className={styles.reaction} title={r.name}>
          <span className={styles.glyph}>{r.emoji}</span>
        </span>
      ))}
    </div>
  )
}
