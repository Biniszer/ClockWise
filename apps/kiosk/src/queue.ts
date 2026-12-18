import type { Stamp } from './stamp';

export type SqlValue = string | number | null;

export interface Sql {
  execAsync(source: string): Promise<void>;
  runAsync(source: string, params: SqlValue[]): Promise<unknown>;
  getAllAsync<T>(source: string, params: SqlValue[]): Promise<T[]>;
}

export const BATCH_SIZE = 1000;

export type QueuedEvent = {
  id: string;
  qr: string;
  kind: string;
  at: string;
  deviceTime: string;
  uncertainTime: boolean;
};

export type QueueStats = { waiting: number; lastSentAt: string | null };

type Row = { id: string; qr: string; kind: string; at: string; device_time: string; uncertain_time: number };

export function queuedEvent(id: string, qr: string, kind: string, s: Stamp): QueuedEvent {
  return {
    id,
    qr,
    kind,
    at: new Date(s.at).toISOString(),
    deviceTime: new Date(s.deviceTime).toISOString(),
    uncertainTime: s.uncertainTime,
  };
}

export async function openQueue(db: Sql) {
  await db.execAsync(`
    CREATE TABLE IF NOT EXISTS attendance_event_queue (
      id TEXT PRIMARY KEY,
      qr TEXT NOT NULL,
      kind TEXT NOT NULL,
      at TEXT NOT NULL,
      device_time TEXT NOT NULL,
      uncertain_time INTEGER NOT NULL,
      sent_at TEXT
    );
    CREATE INDEX IF NOT EXISTS attendance_event_queue_unsent ON attendance_event_queue (id) WHERE sent_at IS NULL;
  `);

  return {
    append: (e: QueuedEvent) =>
      db.runAsync(
        'INSERT INTO attendance_event_queue (id, qr, kind, at, device_time, uncertain_time) VALUES (?, ?, ?, ?, ?, ?)',
        [e.id, e.qr, e.kind, e.at, e.deviceTime, e.uncertainTime ? 1 : 0],
      ),

    unsent: async (limit = BATCH_SIZE): Promise<QueuedEvent[]> => {
      const rows = await db.getAllAsync<Row>(
        'SELECT id, qr, kind, at, device_time, uncertain_time FROM attendance_event_queue WHERE sent_at IS NULL ORDER BY id LIMIT ?',
        [limit],
      );
      return rows.map((r) => ({
        id: r.id,
        qr: r.qr,
        kind: r.kind,
        at: r.at,
        deviceTime: r.device_time,
        uncertainTime: r.uncertain_time === 1,
      }));
    },

    markSent: (ids: string[], sentAt: string) =>
      db.runAsync(
        `UPDATE attendance_event_queue SET sent_at = ? WHERE sent_at IS NULL AND id IN (${ids.map(() => '?').join(', ')})`,
        [sentAt, ...ids],
      ),

    stats: async (): Promise<QueueStats> => {
      const [row] = await db.getAllAsync<{ waiting: number; last_sent_at: string | null }>(
        'SELECT COUNT(*) FILTER (WHERE sent_at IS NULL) AS waiting, MAX(sent_at) AS last_sent_at FROM attendance_event_queue',
        [],
      );
      return { waiting: row.waiting, lastSentAt: row.last_sent_at };
    },
  };
}

export type Queue = Awaited<ReturnType<typeof openQueue>>;

export async function flush(
  queue: Queue,
  submit: (events: QueuedEvent[]) => Promise<{ id: string }[]>,
  now: () => Date,
): Promise<number> {
  let sent = 0;
  for (;;) {
    const batch = await queue.unsent();
    if (batch.length === 0) {
      return sent;
    }
    const results = await submit(batch);
    if (results.length === 0) {
      return sent;
    }
    await queue.markSent(
      results.map((r) => r.id),
      now().toISOString(),
    );
    sent += results.length;
  }
}
