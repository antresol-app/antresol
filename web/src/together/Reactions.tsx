// The reactions that float up at the left edge, on every screen, for two seconds. Nothing in them is touched.
import type { FloatingReaction } from './engine'
import styles from './Reactions.module.css'

export function Reactions({ reactions }: { reactions: FloatingReaction[] }) {
  return (
    <div className={styles.stack} aria-hidden data-testid="together-reactions">
      {reactions.map((r) => (
        <span key={r.key} className={styles.reaction} title={r.name}>
          {r.emoji}
        </span>
      ))}
    </div>
  )
}
