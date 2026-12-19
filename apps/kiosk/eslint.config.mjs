import expo from 'eslint-config-expo/flat.js';

export default [...expo, { ignores: ['android/**', 'src/api/**', '.expo/**'] }];
