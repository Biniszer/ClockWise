import { SseParser } from './person-changes';

describe('WB-02 SseParser', () => {
  it('joins events split between chunks', () => {
    const parser = new SseParser();
    expect(parser.push('event: rea')).toEqual([]);
    expect(parser.push('dy\ndata: {"personId":"p"}\n')).toEqual([]);
    expect(parser.push('\n')).toEqual(['ready']);
  });

  it('skips ping comments and reads several events from one chunk', () => {
    const parser = new SseParser();
    expect(parser.push(': ping\n\nevent: changed\ndata: {}\n\nevent: changed\ndata: {}\n\n')).toEqual([
      'changed',
      'changed',
    ]);
  });

  it('accepts CRLF line endings, also split between chunks', () => {
    const parser = new SseParser();
    expect(parser.push('event: changed\r\ndata: {}\r\n\r')).toEqual([]);
    expect(parser.push('\nevent: ready\r\n\r\n')).toEqual(['changed', 'ready']);
  });

  it('ignores blocks without an event name', () => {
    expect(new SseParser().push('data: {}\n\n')).toEqual([]);
  });
});
