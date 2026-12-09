package app.agyremote.android.crypto

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.security.KeyStore
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

data class PairedIdentity(
    val deviceId: String,
    val host: String,
    val serverPub: ByteArray
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is PairedIdentity) return false
        return deviceId == other.deviceId &&
            host == other.host &&
            serverPub.contentEquals(other.serverPub)
    }

    override fun hashCode(): Int {
        var result = deviceId.hashCode()
        result = 31 * result + host.hashCode()
        result = 31 * result + serverPub.contentHashCode()
        return result
    }
}

interface IdentityVault {
    fun storePairingIdentity(
        cStaticPriv: ByteArray,
        serverPub: ByteArray,
        deviceId: String,
        host: String
    )

    fun loadClientStaticPrivateKey(): ByteArray?
    fun loadServerPublicKey(): ByteArray?
    fun loadDeviceId(): String?
    fun loadHost(): String?
    fun loadPairedIdentity(): PairedIdentity?
    fun isPaired(): Boolean
    fun wipeAll()
}

class KeyStoreVault(context: Context) : IdentityVault {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val encoder = Base64.getUrlEncoder().withoutPadding()
    private val decoder = Base64.getUrlDecoder()

    override fun storePairingIdentity(
        cStaticPriv: ByteArray,
        serverPub: ByteArray,
        deviceId: String,
        host: String
    ) {
        require(cStaticPriv.size == E2eeEngine.KEY_SIZE) { "cStaticPriv must be 32 bytes" }
        require(serverPub.size == E2eeEngine.KEY_SIZE) { "serverPub must be 32 bytes" }
        require(deviceId.isNotBlank()) { "deviceId must not be blank" }
        require(host.isNotBlank()) { "host must not be blank" }

        val cipher = Cipher.getInstance(AES_GCM_TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, getOrCreateMasterKey())
        val encryptedPriv = cipher.doFinal(cStaticPriv)
        val iv = cipher.iv

        prefs.edit()
            .putString(KEY_CLIENT_PRIV_CT, encoder.encodeToString(encryptedPriv))
            .putString(KEY_CLIENT_PRIV_IV, encoder.encodeToString(iv))
            .putString(KEY_SERVER_PUB, encoder.encodeToString(serverPub))
            .putString(KEY_DEVICE_ID, deviceId)
            .putString(KEY_HOST, host)
            .commit()
    }

    override fun loadClientStaticPrivateKey(): ByteArray? {
        val ctB64 = prefs.getString(KEY_CLIENT_PRIV_CT, null) ?: return null
        val ivB64 = prefs.getString(KEY_CLIENT_PRIV_IV, null) ?: return null
        val key = loadExistingMasterKey() ?: return null

        val ciphertext = decoder.decode(ctB64)
        val iv = decoder.decode(ivB64)
        val cipher = Cipher.getInstance(AES_GCM_TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(GCM_TAG_BITS, iv))
        return cipher.doFinal(ciphertext)
    }

    override fun loadServerPublicKey(): ByteArray? {
        val raw = prefs.getString(KEY_SERVER_PUB, null) ?: return null
        return decoder.decode(raw)
    }

    override fun loadDeviceId(): String? = prefs.getString(KEY_DEVICE_ID, null)

    override fun loadHost(): String? = prefs.getString(KEY_HOST, null)

    override fun loadPairedIdentity(): PairedIdentity? {
        val deviceId = loadDeviceId() ?: return null
        val host = loadHost() ?: return null
        val serverPub = loadServerPublicKey() ?: return null
        if (prefs.getString(KEY_CLIENT_PRIV_CT, null) == null) return null
        return PairedIdentity(deviceId = deviceId, host = host, serverPub = serverPub)
    }

    override fun isPaired(): Boolean = loadPairedIdentity() != null

    override fun wipeAll() {
        prefs.edit().clear().commit()
        val keyStore = KeyStore.getInstance(ANDROID_KEYSTORE).apply { load(null) }
        if (keyStore.containsAlias(MASTER_KEY_ALIAS)) {
            keyStore.deleteEntry(MASTER_KEY_ALIAS)
        }
    }

    private fun getOrCreateMasterKey(): SecretKey {
        loadExistingMasterKey()?.let { return it }
        val keyGenerator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, ANDROID_KEYSTORE)
        val spec = KeyGenParameterSpec.Builder(
            MASTER_KEY_ALIAS,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT
        )
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .setKeySize(256)
            .setRandomizedEncryptionRequired(true)
            .build()
        keyGenerator.init(spec)
        return keyGenerator.generateKey()
    }

    private fun loadExistingMasterKey(): SecretKey? {
        val keyStore = KeyStore.getInstance(ANDROID_KEYSTORE).apply { load(null) }
        val entry = keyStore.getEntry(MASTER_KEY_ALIAS, null) as? KeyStore.SecretKeyEntry
        return entry?.secretKey
    }

    companion object {
        private const val ANDROID_KEYSTORE = "AndroidKeyStore"
        private const val MASTER_KEY_ALIAS = "agyremote_master_key_v1"
        private const val AES_GCM_TRANSFORMATION = "AES/GCM/NoPadding"
        private const val GCM_TAG_BITS = 128

        private const val PREFS_NAME = "agyremote_vault_prefs"
        private const val KEY_CLIENT_PRIV_CT = "c_static_priv_ct"
        private const val KEY_CLIENT_PRIV_IV = "c_static_priv_iv"
        private const val KEY_SERVER_PUB = "server_pub"
        private const val KEY_DEVICE_ID = "device_id"
        private const val KEY_HOST = "host"
    }
}
