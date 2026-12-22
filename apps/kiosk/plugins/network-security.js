const { withAndroidManifest, withDangerousMod } = require('expo/config-plugins');
const fs = require('fs');
const path = require('path');

const securityConfig = (cleartext) => `<?xml version="1.0" encoding="utf-8"?>
<network-security-config>
  <base-config cleartextTrafficPermitted="${cleartext}">
    <trust-anchors>
      <certificates src="system" />
      <certificates src="user" />
    </trust-anchors>
  </base-config>
</network-security-config>
`;

const sourceSets = [
  ['main', false],
  ['debug', true],
  ['debugOptimized', true],
];

module.exports = (config) => {
  config = withAndroidManifest(config, (c) => {
    c.modResults.manifest.application[0].$['android:networkSecurityConfig'] = '@xml/network_security_config';
    return c;
  });
  return withDangerousMod(config, [
    'android',
    async (c) => {
      for (const [sourceSet, cleartext] of sourceSets) {
        const dir = path.join(c.modRequest.platformProjectRoot, 'app', 'src', sourceSet, 'res', 'xml');
        fs.mkdirSync(dir, { recursive: true });
        fs.writeFileSync(path.join(dir, 'network_security_config.xml'), securityConfig(cleartext));
      }
      return c;
    },
  ]);
};
