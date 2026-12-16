import { uuidv7 } from './uuid';

describe('uuidv7', () => {
  it('has version 7, the RFC variant and the timestamp in front', () => {
    const id = uuidv7(0x0190_1234_5678);
    expect(id).toMatch(/^01901234-5678-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  });
});
