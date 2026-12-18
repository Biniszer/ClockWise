const preset = require('jest-expo/jest-preset');

module.exports = {
  preset: 'jest-expo',
  testPathIgnorePatterns: ['/node_modules/', '/android/'],
  transformIgnorePatterns: [
    preset.transformIgnorePatterns[0].replace('|standard-navigation', '|standard-navigation|@noble'),
    ...preset.transformIgnorePatterns.slice(1),
  ],
};
