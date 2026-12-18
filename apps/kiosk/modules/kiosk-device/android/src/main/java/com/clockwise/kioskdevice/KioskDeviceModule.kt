package com.clockwise.kioskdevice

import android.app.admin.DevicePolicyManager
import android.content.ComponentName
import android.content.Context
import android.os.SystemClock
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import expo.modules.kotlin.exception.Exceptions
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.PrivateKey
import java.security.Signature

private const val KEYSTORE = "AndroidKeyStore"
private const val ALIAS = "clockwise-device"

class KioskDeviceModule : Module() {
  override fun definition() = ModuleDefinition {
    Name("KioskDevice")

    AsyncFunction("createKey") {
      val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_RSA, KEYSTORE)
      generator.initialize(
        KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_SIGN)
          .setKeySize(2048)
          .setDigests(KeyProperties.DIGEST_SHA256)
          .setSignaturePaddings(KeyProperties.SIGNATURE_PADDING_RSA_PKCS1)
          .build()
      )
      val der = Base64.encodeToString(generator.generateKeyPair().public.encoded, Base64.NO_WRAP)
      "-----BEGIN PUBLIC KEY-----\n" + der.chunked(64).joinToString("\n") + "\n-----END PUBLIC KEY-----\n"
    }

    AsyncFunction("sign") { data: String ->
      val keyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }
      val key = keyStore.getKey(ALIAS, null) as PrivateKey
      val signature = Signature.getInstance("SHA256withRSA").apply {
        initSign(key)
        update(data.toByteArray(Charsets.UTF_8))
      }
      Base64.encodeToString(signature.sign(), Base64.URL_SAFE or Base64.NO_WRAP or Base64.NO_PADDING)
    }

    Function("elapsedRealtime") {
      SystemClock.elapsedRealtime().toDouble()
    }

    Function("startLockTask") {
      val activity = appContext.currentActivity ?: throw Exceptions.MissingActivity()
      val policy = activity.getSystemService(Context.DEVICE_POLICY_SERVICE) as DevicePolicyManager
      if (!policy.isDeviceOwnerApp(activity.packageName)) {
        return@Function false
      }
      policy.setLockTaskPackages(ComponentName(activity, KioskAdminReceiver::class.java), arrayOf(activity.packageName))
      activity.runOnUiThread { activity.startLockTask() }
      true
    }

    Function("stopLockTask") {
      val activity = appContext.currentActivity ?: throw Exceptions.MissingActivity()
      activity.runOnUiThread { activity.stopLockTask() }
    }
  }
}
