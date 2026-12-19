import en from './locales/en.json';
import pl from './locales/pl.json';

function keys(value: object, prefix = ''): string[] {
  return Object.entries(value).flatMap(([k, v]) =>
    typeof v === 'object' ? keys(v as object, `${prefix}${k}.`) : [`${prefix}${k}`],
  );
}

test('the Polish translation has exactly the English source keys', () => {
  expect(keys(pl).sort()).toEqual(keys(en).sort());
});
