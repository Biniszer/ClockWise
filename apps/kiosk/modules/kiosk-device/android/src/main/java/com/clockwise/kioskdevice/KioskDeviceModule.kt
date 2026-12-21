package com.clockwise.kioskdevice

import android.app.admin.DevicePolicyManager
import android.content.ComponentName
import android.content.Context
import android.os.SystemClock
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import expo.modules.kotlin.exception.CodedException
import expo.modules.kotlin.exception.Exceptions
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import java.net.URI
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.Signature
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
import javax.net.ssl.X509TrustManager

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

    AsyncFunction("installInstanceCa") { url: String, sha256: String ->
      val context = appContext.reactContext ?: throw Exceptions.ReactContextLost()
      val policy = context.getSystemService(Context.DEVICE_POLICY_SERVICE) as DevicePolicyManager
      if (!policy.isDeviceOwnerApp(context.packageName)) {
        return@AsyncFunction false
      }
      val admin = ComponentName(context, KioskAdminReceiver::class.java)
      val uri = URI(url)
      val host = uri.host
      val port = if (uri.port == -1) 443 else uri.port
      if (uri.scheme != "https") {
        throw CodedException("ca_not_in_chain", "instance address is not https", null)
      }
      var collectedChain: Array<out X509Certificate>? = null
      val trustManager = object : X509TrustManager {
        override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) {
          throw CertificateException()
        }
        override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {
          collectedChain = chain
        }
        override fun getAcceptedIssuers(): Array<X509Certificate> = arrayOf()
      }
      val sslContext = SSLContext.getInstance("TLS")
      sslContext.init(null, arrayOf(trustManager), null)
      val socket = sslContext.socketFactory.createSocket(host, port) as SSLSocket
      socket.use {
        it.soTimeout = 10_000
        it.startHandshake()
      }
      val chain = collectedChain ?: throw CodedException("ca_not_in_chain", "no certificate in the chain matches the pairing QR", null)
      val ca = chain.filter { it.basicConstraints >= 0 }.firstOrNull {
        MessageDigest.getInstance("SHA-256").digest(it.encoded).joinToString("") { "%02x".format(it) } == sha256
      } ?: throw CodedException("ca_not_in_chain", "no certificate in the chain matches the pairing QR", null)
      if (policy.hasCaCertInstalled(admin, ca.encoded)) {
        return@AsyncFunction true
      }
      if (!policy.installCaCert(admin, ca.encoded)) {
        throw CodedException("ca_install_failed", "installing the instance CA failed", null)
      }
      true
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
