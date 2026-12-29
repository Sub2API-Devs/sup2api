/** Runs worker over items, at most `limit` at a time, in order. Rejects with the first failure. */
export async function runPool<T>(items: readonly T[], limit: number, worker: (item: T) => Promise<void>): Promise<void> {
  const queue = [...items]
  async function drain(): Promise<void> {
    for (let item = queue.shift(); item !== undefined; item = queue.shift()) await worker(item)
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, drain))
}
