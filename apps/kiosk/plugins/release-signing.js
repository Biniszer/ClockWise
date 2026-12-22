const { withAppBuildGradle } = require('expo/config-plugins');

const ANCHOR_SIGNING_CONFIGS = '    signingConfigs {';
const ANCHOR_BUILD_TYPES = 'buildTypes {';
const ANCHOR_RELEASE = 'release {';
const ANCHOR_DEBUG_SIGNING = 'signingConfig signingConfigs.debug';
const MARKER_RELEASE_SIGNING = 'signingConfig signingConfigs.release';

const RELEASE_SIGNING_CONFIG_BLOCK = `        release {
            if (findProperty('clockwiseKioskStoreFile')) {
                storeFile file(findProperty('clockwiseKioskStoreFile'))
                storePassword findProperty('clockwiseKioskStorePassword')
                keyAlias findProperty('clockwiseKioskKeyAlias')
                keyPassword findProperty('clockwiseKioskKeyPassword')
            }
        }
`;

function applyReleaseSigning(contents) {
  if (contents.includes(MARKER_RELEASE_SIGNING)) {
    return contents;
  }

  const signingConfigsAnchor = ANCHOR_SIGNING_CONFIGS + '\n';
  const signingConfigsIndex = contents.indexOf(signingConfigsAnchor);
  if (signingConfigsIndex === -1) {
    throw new Error(`Missing anchor: ${ANCHOR_SIGNING_CONFIGS}`);
  }
  const insertAt = signingConfigsIndex + signingConfigsAnchor.length;
  contents = contents.slice(0, insertAt) + RELEASE_SIGNING_CONFIG_BLOCK + contents.slice(insertAt);

  const buildTypesIndex = contents.indexOf(ANCHOR_BUILD_TYPES);
  if (buildTypesIndex === -1) {
    throw new Error(`Missing anchor: ${ANCHOR_BUILD_TYPES}`);
  }
  const releaseIndex = contents.indexOf(ANCHOR_RELEASE, buildTypesIndex);
  if (releaseIndex === -1) {
    throw new Error(`Missing anchor: ${ANCHOR_RELEASE}`);
  }
  const debugIndex = contents.indexOf(ANCHOR_DEBUG_SIGNING, releaseIndex);
  if (debugIndex === -1) {
    throw new Error(`Missing anchor: ${ANCHOR_DEBUG_SIGNING}`);
  }
  return (
    contents.slice(0, debugIndex) + MARKER_RELEASE_SIGNING + contents.slice(debugIndex + ANCHOR_DEBUG_SIGNING.length)
  );
}

module.exports = (config) => {
  const rawVersionCode = process.env.CLOCKWISE_KIOSK_VERSION_CODE;
  if (rawVersionCode !== undefined) {
    const versionCode = Number(rawVersionCode);
    if (!Number.isInteger(versionCode) || versionCode <= 0) {
      throw new Error(`CLOCKWISE_KIOSK_VERSION_CODE must be a positive integer, got: ${rawVersionCode}`);
    }
    config.android = { ...config.android, versionCode };
  }

  return withAppBuildGradle(config, (c) => {
    if (c.modResults.language !== 'groovy') {
      throw new Error(`Expected groovy language in android/app/build.gradle, got: ${c.modResults.language}`);
    }
    c.modResults.contents = applyReleaseSigning(c.modResults.contents);
    return c;
  });
};
