import { DatabaseSync } from 'node:sqlite';

import { choose, type Pending } from './punch';
import { flush, openQueue, type QueuedEvent, type Sql, type SqlValue } from './queue';
import { stamp } from './stamp';

function memoryDb(): Sql {
  const db = new DatabaseSync(':memory:');
  return {
    execAsync: async (source) => {
      db.exec(source);
    },
    runAsync: async (source, params: SqlValue[]) => db.prepare(source).run(...params),
    getAllAsync: async <T>(source: string, params: SqlValue[]) => db.prepare(source).all(...params) as T[],
  };
}

const scannedAt = Date.parse('2026-12-10T08:00:00Z');

function pending(qr: string): Pending {
  return {
    qr,
    personId: 'person',
    stamp: stamp({ serverTime: scannedAt, elapsed: 0 }, 0, scannedAt),
    scannedElapsed: 0,
  };
}

test('offline the queue grows, back online one batch empties it and records the send time', async () => {
  const queue = await openQueue(memoryDb());
  const sentBatches: QueuedEvent[][] = [];
  let online = false;
  const submit = async (events: QueuedEvent[]) => {
    if (!online) {
      throw new Error('offline');
    }
    sentBatches.push(events);
    return events.map((e) => ({ id: e.id, status: 'accepted' }));
  };

  await queue.append(choose(pending('qr-a'), 'in', 1000, '0193b3a0-0000-7000-8000-00000000000a')!);
  await queue.append(choose(pending('qr-b'), 'out', 2000, '0193b3a0-0000-7000-8000-00000000000b')!);
  await expect(flush(queue, submit, () => new Date(scannedAt))).rejects.toThrow('offline');
  expect(await queue.stats()).toEqual({ waiting: 2, lastSentAt: null });

  online = true;
  const sent = await flush(queue, submit, () => new Date('2026-12-10T08:05:00Z'));

  expect(sent).toBe(2);
  expect(sentBatches).toHaveLength(1);
  expect(sentBatches[0]).toEqual([
    {
      id: '0193b3a0-0000-7000-8000-00000000000a',
      qr: 'qr-a',
      kind: 'in',
      at: '2026-12-10T08:00:00.000Z',
      deviceTime: '2026-12-10T08:00:00.000Z',
      uncertainTime: false,
    },
    expect.objectContaining({ qr: 'qr-b', kind: 'out' }),
  ]);
  expect(await queue.stats()).toEqual({ waiting: 0, lastSentAt: '2026-12-10T08:05:00.000Z' });
});

test('more events than one batch are sent in batches of at most 1000', async () => {
  const queue = await openQueue(memoryDb());
  const sizes: number[] = [];
  for (let i = 0; i < 1001; i++) {
    await queue.append(choose(pending(`qr-${i}`), 'in', 0, `id-${String(i).padStart(5, '0')}`)!);
  }

  await flush(
    queue,
    async (events) => {
      sizes.push(events.length);
      return events;
    },
    () => new Date(),
  );

  expect(sizes).toEqual([1000, 1]);
});

test('no kind chosen within 10 s cancels the punch, nothing is queued', async () => {
  const queue = await openQueue(memoryDb());

  const event = choose(pending('qr-a'), 'in', 10_000, 'late');
  if (event) {
    await queue.append(event);
  }

  expect(event).toBeNull();
  expect(await queue.stats()).toEqual({ waiting: 0, lastSentAt: null });
});

test('the punch time is the scan moment, not the moment of choosing', () => {
  const event = choose(pending('qr-a'), 'break_start', 9_999, 'id');

  expect(event?.at).toBe('2026-12-10T08:00:00.000Z');
});
