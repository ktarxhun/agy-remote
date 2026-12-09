package app.agyremote.android.crypto

import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.security.KeyFactory
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.PublicKey
import java.security.SecureRandom
import java.security.spec.PKCS8EncodedKeySpec
import java.security.spec.X509EncodedKeySpec
import javax.crypto.Cipher
import javax.crypto.KeyAgreement
import javax.crypto.Mac
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

data class X25519KeyPair(
    val privateKey: ByteArray,
    val publicKey: ByteArray
) {
    fun wipe() {
        privateKey.fill(0)
    }

    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is X25519KeyPair) return false
        return privateKey.contentEquals(other.privateKey) && publicKey.contentEquals(other.publicKey)
    }

    override fun hashCode(): Int = 31 * privateKey.contentHashCode() + publicKey.contentHashCode()
}

data class SessionKeys(
    val clientToServer: ByteArray,
    val serverToClient: ByteArray,
    val tagKey: ByteArray
) {
    fun wipe() {
        clientToServer.fill(0)
        serverToClient.fill(0)
        tagKey.fill(0)
    }

    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is SessionKeys) return false
        return clientToServer.contentEquals(other.clientToServer) &&
            serverToClient.contentEquals(other.serverToClient) &&
            tagKey.contentEquals(other.tagKey)
    }

    override fun hashCode(): Int {
        var result = clientToServer.contentHashCode()
        result = 31 * result + serverToClient.contentHashCode()
        result = 31 * result + tagKey.contentHashCode()
        return result
    }
}

object E2eeEngine {
    const val KEY_SIZE = 32
    const val PAIRING_NONCE_SIZE = 12
    const val PAIRING_TAG_SIZE = 16
    private const val PAIRING_HKDF_INFO = "agyremote-pair-v1"
    private const val HKDF_INFO_C2S = "agyremote-v1-c2s"
    private const val HKDF_INFO_S2C = "agyremote-v1-s2c"
    private const val HKDF_INFO_TAG = "agyremote-v1-tag"
    private const val GCM_TAG_BITS = 128

    // ASN.1 X.509 SPKI prefix for OID 1.3.101.110 (X25519), followed by 32 raw public bytes.
    private val X25519_SPKI_PREFIX = byteArrayOf(
        0x30, 0x2A, 0x30, 0x05, 0x06, 0x03, 0x2B, 0x65, 0x6E, 0x03, 0x21, 0x00
    )

    // ASN.1 PKCS#8 prefix for OID 1.3.101.110 (X25519), followed by 32 raw private bytes.
    private val X25519_PKCS8_PREFIX = byteArrayOf(
        0x30, 0x2E, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06,
        0x03, 0x2B, 0x65, 0x6E, 0x04, 0x22, 0x04, 0x20
    )

    // Marker inside PKCS#8 immediately preceding the 32-byte raw X25519 scalar.
    private val X25519_PKCS8_KEY_MARKER = byteArrayOf(
        0x06, 0x03, 0x2B, 0x65, 0x6E, 0x04, 0x22, 0x04, 0x20
    )

    // RFC 7748 X25519 u-coordinate basepoint (9 followed by 31 zero bytes).
    private val X25519_BASEPOINT = ByteArray(KEY_SIZE).apply { this[0] = 9 }

    private val secureRandom = SecureRandom()

    fun generateKeyPair(): X25519KeyPair {
        val kpg = KeyPairGenerator.getInstance("X25519")
        val kp = kpg.generateKeyPair()
        val priv = extractRawPrivateKey(kp.private.encoded)
        val pub = extractRawPublicKey(kp.public.encoded)
        return X25519KeyPair(privateKey = priv, publicKey = pub)
    }

    fun publicFromPrivate(privateKey: ByteArray): ByteArray {
        require(privateKey.size == KEY_SIZE) { "X25519 private key must be 32 bytes" }
        return x25519SharedSecret(privateKey, X25519_BASEPOINT)
    }

    fun sealPairing(
        serverPub: ByteArray,
        pairToken: ByteArray,
        plaintext: ByteArray,
        fixedEphPriv: ByteArray? = null,
        fixedNonce: ByteArray? = null
    ): ByteArray {
        require(serverPub.size == KEY_SIZE) { "serverPub must be 32 bytes" }
        require(pairToken.isNotEmpty()) { "pairToken must not be empty" }

        val ephKP = if (fixedEphPriv != null) {
            require(fixedEphPriv.size == KEY_SIZE) { "fixedEphPriv must be 32 bytes" }
            X25519KeyPair(
                privateKey = fixedEphPriv.copyOf(),
                publicKey = publicFromPrivate(fixedEphPriv)
            )
        } else {
            generateKeyPair()
        }

        val nonce = if (fixedNonce != null) {
            require(fixedNonce.size == PAIRING_NONCE_SIZE) { "fixedNonce must be 12 bytes" }
            fixedNonce.copyOf()
        } else {
            ByteArray(PAIRING_NONCE_SIZE).also { secureRandom.nextBytes(it) }
        }

        var shared: ByteArray? = null
        var aesKey: ByteArray? = null
        try {
            shared = x25519SharedSecret(ephKP.privateKey, serverPub)
            aesKey = hkdfSha256(
                ikm = shared,
                salt = pairToken,
                info = PAIRING_HKDF_INFO.encodeToByteArray(),
                length = KEY_SIZE
            )
            val aad = ByteArray(KEY_SIZE * 2).apply {
                System.arraycopy(ephKP.publicKey, 0, this, 0, KEY_SIZE)
                System.arraycopy(serverPub, 0, this, KEY_SIZE, KEY_SIZE)
            }
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(
                Cipher.ENCRYPT_MODE,
                SecretKeySpec(aesKey, "AES"),
                GCMParameterSpec(GCM_TAG_BITS, nonce)
            )
            cipher.updateAAD(aad)
            val ciphertext = cipher.doFinal(plaintext)

            return ByteArray(KEY_SIZE + PAIRING_NONCE_SIZE + ciphertext.size).apply {
                System.arraycopy(ephKP.publicKey, 0, this, 0, KEY_SIZE)
                System.arraycopy(nonce, 0, this, KEY_SIZE, PAIRING_NONCE_SIZE)
                System.arraycopy(ciphertext, 0, this, KEY_SIZE + PAIRING_NONCE_SIZE, ciphertext.size)
            }
        } finally {
            ephKP.wipe()
            nonce.fill(0)
            shared?.fill(0)
            aesKey?.fill(0)
        }
    }

    fun openPairing(
        recipientPriv: ByteArray,
        pairToken: ByteArray,
        envelope: ByteArray
    ): ByteArray {
        require(recipientPriv.size == KEY_SIZE) { "recipientPriv must be 32 bytes" }
        require(pairToken.isNotEmpty()) { "pairToken must not be empty" }
        val minLen = KEY_SIZE + PAIRING_NONCE_SIZE + PAIRING_TAG_SIZE
        require(envelope.size >= minLen) { "Invalid pairing envelope length: ${envelope.size}" }

        val recipientPub = publicFromPrivate(recipientPriv)
        val ephPub = envelope.copyOfRange(0, KEY_SIZE)
        val nonce = envelope.copyOfRange(KEY_SIZE, KEY_SIZE + PAIRING_NONCE_SIZE)
        val ciphertext = envelope.copyOfRange(KEY_SIZE + PAIRING_NONCE_SIZE, envelope.size)

        var shared: ByteArray? = null
        var aesKey: ByteArray? = null
        return try {
            shared = x25519SharedSecret(recipientPriv, ephPub)
            aesKey = hkdfSha256(
                ikm = shared,
                salt = pairToken,
                info = PAIRING_HKDF_INFO.encodeToByteArray(),
                length = KEY_SIZE
            )
            val aad = ByteArray(KEY_SIZE * 2).apply {
                System.arraycopy(ephPub, 0, this, 0, KEY_SIZE)
                System.arraycopy(recipientPub, 0, this, KEY_SIZE, KEY_SIZE)
            }
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(
                Cipher.DECRYPT_MODE,
                SecretKeySpec(aesKey, "AES"),
                GCMParameterSpec(GCM_TAG_BITS, nonce)
            )
            cipher.updateAAD(aad)
            cipher.doFinal(ciphertext)
        } finally {
            shared?.fill(0)
            aesKey?.fill(0)
        }
    }

    fun deriveClientSession(
        cStaticPriv: ByteArray,
        cEphPriv: ByteArray,
        sStaticPub: ByteArray,
        sEphPub: ByteArray,
        challenge: ByteArray
    ): SessionKeys {
        require(cStaticPriv.size == KEY_SIZE) { "cStaticPriv must be 32 bytes" }
        require(cEphPriv.size == KEY_SIZE) { "cEphPriv must be 32 bytes" }
        require(sStaticPub.size == KEY_SIZE) { "sStaticPub must be 32 bytes" }
        require(sEphPub.size == KEY_SIZE) { "sEphPub must be 32 bytes" }
        require(challenge.isNotEmpty()) { "challenge must not be empty" }

        var dh1: ByteArray? = null
        var dh2: ByteArray? = null
        var dh3: ByteArray? = null
        var ikm: ByteArray? = null
        var prk: ByteArray? = null
        try {
            dh1 = x25519SharedSecret(cEphPriv, sStaticPub)
            dh2 = x25519SharedSecret(cStaticPriv, sEphPub)
            dh3 = x25519SharedSecret(cEphPriv, sEphPub)

            ikm = ByteArray(KEY_SIZE * 3).apply {
                System.arraycopy(dh1, 0, this, 0, KEY_SIZE)
                System.arraycopy(dh2, 0, this, KEY_SIZE, KEY_SIZE)
                System.arraycopy(dh3, 0, this, KEY_SIZE * 2, KEY_SIZE)
            }

            prk = hkdfExtract(salt = challenge, ikm = ikm)
            val kC2s = hkdfExpand(prk, HKDF_INFO_C2S.encodeToByteArray(), KEY_SIZE)
            val kS2c = hkdfExpand(prk, HKDF_INFO_S2C.encodeToByteArray(), KEY_SIZE)
            val kTag = hkdfExpand(prk, HKDF_INFO_TAG.encodeToByteArray(), KEY_SIZE)
            return SessionKeys(
                clientToServer = kC2s,
                serverToClient = kS2c,
                tagKey = kTag
            )
        } finally {
            dh1?.fill(0)
            dh2?.fill(0)
            dh3?.fill(0)
            ikm?.fill(0)
            prk?.fill(0)
        }
    }

    fun deriveSubkey(rootKey: ByteArray, info: String): ByteArray {
        require(rootKey.size == KEY_SIZE) { "rootKey must be 32 bytes" }
        require(info.isNotEmpty()) { "subkey info must not be empty" }
        return hkdfSha256(
            ikm = rootKey,
            salt = null,
            info = info.encodeToByteArray(),
            length = KEY_SIZE
        )
    }

    fun computeHandshakeTag(
        tagKey: ByteArray,
        deviceId: String,
        cEphPub: ByteArray,
        sEphPub: ByteArray,
        challenge: ByteArray
    ): ByteArray {
        require(tagKey.size == KEY_SIZE) { "tagKey must be 32 bytes" }
        require(cEphPub.size == KEY_SIZE) { "cEphPub must be 32 bytes" }
        require(sEphPub.size == KEY_SIZE) { "sEphPub must be 32 bytes" }

        val devBytes = deviceId.encodeToByteArray()
        val totalLen = 4 + devBytes.size + KEY_SIZE + KEY_SIZE + 4 + challenge.size
        val transcript = ByteBuffer.allocate(totalLen).order(ByteOrder.BIG_ENDIAN).apply {
            putInt(devBytes.size)
            put(devBytes)
            put(cEphPub)
            put(sEphPub)
            putInt(challenge.size)
            put(challenge)
        }.array()

        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(tagKey, "HmacSHA256"))
        return mac.doFinal(transcript)
    }

    fun verifyHandshakeTag(
        tagKey: ByteArray,
        deviceId: String,
        cEphPub: ByteArray,
        sEphPub: ByteArray,
        challenge: ByteArray,
        tag: ByteArray
    ): Boolean {
        if (tag.size != KEY_SIZE) return false
        val expected = computeHandshakeTag(tagKey, deviceId, cEphPub, sEphPub, challenge)
        return MessageDigest.isEqual(expected, tag)
    }

    private fun x25519SharedSecret(privBytes: ByteArray, pubBytes: ByteArray): ByteArray {
        val kf = KeyFactory.getInstance("X25519")
        val priv: PrivateKey = kf.generatePrivate(PKCS8EncodedKeySpec(X25519_PKCS8_PREFIX + privBytes))
        val pub: PublicKey = kf.generatePublic(X509EncodedKeySpec(X25519_SPKI_PREFIX + pubBytes))
        val ka = KeyAgreement.getInstance("X25519")
        ka.init(priv)
        ka.doPhase(pub, true)
        val secret = ka.generateSecret()
        require(secret.size == KEY_SIZE && secret.any { it != 0.toByte() }) {
            "Rejected low-order or invalid X25519 shared secret"
        }
        return secret
    }

    private fun extractRawPublicKey(spkiEncoded: ByteArray): ByteArray {
        require(
            spkiEncoded.size == X25519_SPKI_PREFIX.size + KEY_SIZE &&
                spkiEncoded.copyOfRange(0, X25519_SPKI_PREFIX.size).contentEquals(X25519_SPKI_PREFIX)
        ) {
            "Unexpected X25519 SPKI encoding"
        }
        return spkiEncoded.copyOfRange(X25519_SPKI_PREFIX.size, spkiEncoded.size)
    }

    private fun extractRawPrivateKey(pkcs8Encoded: ByteArray): ByteArray {
        if (pkcs8Encoded.size == X25519_PKCS8_PREFIX.size + KEY_SIZE &&
            pkcs8Encoded.copyOfRange(0, X25519_PKCS8_PREFIX.size).contentEquals(X25519_PKCS8_PREFIX)
        ) {
            return pkcs8Encoded.copyOfRange(X25519_PKCS8_PREFIX.size, pkcs8Encoded.size)
        }
        // Fallback for v2 PKCS#8 encodings with trailing public key attributes.
        val markerIdx = findSubarray(pkcs8Encoded, X25519_PKCS8_KEY_MARKER)
        require(markerIdx >= 0 && markerIdx + X25519_PKCS8_KEY_MARKER.size + KEY_SIZE <= pkcs8Encoded.size) {
            "Unexpected X25519 PKCS#8 encoding"
        }
        val start = markerIdx + X25519_PKCS8_KEY_MARKER.size
        return pkcs8Encoded.copyOfRange(start, start + KEY_SIZE)
    }

    private fun findSubarray(haystack: ByteArray, needle: ByteArray): Int {
        outer@ for (i in 0..(haystack.size - needle.size)) {
            for (j in needle.indices) {
                if (haystack[i + j] != needle[j]) continue@outer
            }
            return i
        }
        return -1
    }

    private fun hkdfSha256(
        ikm: ByteArray,
        salt: ByteArray?,
        info: ByteArray,
        length: Int
    ): ByteArray {
        val prk = hkdfExtract(salt, ikm)
        return try {
            hkdfExpand(prk, info, length)
        } finally {
            prk.fill(0)
        }
    }

    private fun hkdfExtract(salt: ByteArray?, ikm: ByteArray): ByteArray {
        val effectiveSalt = if (salt == null || salt.isEmpty()) ByteArray(KEY_SIZE) else salt
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(effectiveSalt, "HmacSHA256"))
        return mac.doFinal(ikm)
    }

    private fun hkdfExpand(prk: ByteArray, info: ByteArray, length: Int): ByteArray {
        require(length in 1..(255 * KEY_SIZE)) { "Invalid HKDF output length: $length" }
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(prk, "HmacSHA256"))

        val out = ByteArray(length)
        var t = ByteArray(0)
        var pos = 0
        var counter = 1
        while (pos < length) {
            mac.reset()
            mac.update(t)
            mac.update(info)
            mac.update(counter.toByte())
            t = mac.doFinal()
            val toCopy = minOf(t.size, length - pos)
            System.arraycopy(t, 0, out, pos, toCopy)
            pos += toCopy
            counter++
        }
        t.fill(0)
        return out
    }
}

class FrameCipher(
    sid: String,
    sendKey: ByteArray,
    recvKey: ByteArray,
    sendDir: ByteArray = DIR_C2S,
    recvDir: ByteArray = DIR_S2C
) {
    companion object {
        private const val SEQ_SIZE = 8
        private const val TAG_SIZE = 16
        private const val MIN_FRAME_SIZE = SEQ_SIZE + TAG_SIZE
        private const val NONCE_SIZE = 12
        private const val DIR_SIZE = 4
        private const val GCM_TAG_BITS = 128

        val DIR_C2S = byteArrayOf('C'.code.toByte(), '2'.code.toByte(), 'S'.code.toByte(), 0)
        val DIR_S2C = byteArrayOf('S'.code.toByte(), '2'.code.toByte(), 'C'.code.toByte(), 0)
    }

    private val sidBytes: ByteArray = sid.encodeToByteArray()
    private val sendKeyBytes: ByteArray
    private val recvKeyBytes: ByteArray
    private val sendDirBytes: ByteArray
    private val recvDirBytes: ByteArray

    private val sendLock = Any()
    private val recvLock = Any()

    private var nextSendSeq: Long = 1L
    private var sendExhausted: Boolean = false
    private var expectedRecvSeq: Long = 1L
    private var recvExhausted: Boolean = false

    @Volatile
    private var wiped: Boolean = false

    init {
        require(sendKey.size == E2eeEngine.KEY_SIZE) { "sendKey must be 32 bytes" }
        require(recvKey.size == E2eeEngine.KEY_SIZE) { "recvKey must be 32 bytes" }
        require(sendDir.size == DIR_SIZE) { "sendDir must be 4 bytes" }
        require(recvDir.size == DIR_SIZE) { "recvDir must be 4 bytes" }
        sendKeyBytes = sendKey.copyOf()
        recvKeyBytes = recvKey.copyOf()
        sendDirBytes = sendDir.copyOf()
        recvDirBytes = recvDir.copyOf()
    }

    fun encrypt(plaintext: ByteArray): ByteArray = synchronized(sendLock) {
        check(!wiped) { "FrameCipher has been wiped" }
        check(!sendExhausted) { "Frame sequence counter exhausted" }

        val seq = nextSendSeq
        val frame = sealFrame(sendKeyBytes, sendDirBytes, seq, plaintext)
        nextSendSeq = seq + 1L
        if (nextSendSeq == 0L) {
            sendExhausted = true
        }
        frame
    }

    fun decrypt(frame: ByteArray): ByteArray = synchronized(recvLock) {
        check(!wiped) { "FrameCipher has been wiped" }
        check(!recvExhausted) { "Frame sequence counter exhausted" }
        require(frame.size >= MIN_FRAME_SIZE) { "Frame too short: ${frame.size}" }

        val seq = readBigEndianLong(frame)
        require(seq != 0L && seq == expectedRecvSeq) {
            "Unexpected frame sequence number: got $seq want $expectedRecvSeq"
        }

        val plaintext = openFrame(recvKeyBytes, recvDirBytes, seq, frame)
        expectedRecvSeq = seq + 1L
        if (expectedRecvSeq == 0L) {
            recvExhausted = true
        }
        plaintext
    }

    fun encryptWithSeq(seq: Long, plaintext: ByteArray): ByteArray = synchronized(sendLock) {
        check(!wiped) { "FrameCipher has been wiped" }
        sealFrame(sendKeyBytes, sendDirBytes, seq, plaintext)
    }

    fun decryptWithSeq(expectedSeq: Long, frame: ByteArray): ByteArray = synchronized(recvLock) {
        check(!wiped) { "FrameCipher has been wiped" }
        require(frame.size >= MIN_FRAME_SIZE) { "Frame too short: ${frame.size}" }

        val seq = readBigEndianLong(frame)
        require(seq == expectedSeq) {
            "Unexpected frame sequence number: got $seq want $expectedSeq"
        }
        openFrame(recvKeyBytes, recvDirBytes, seq, frame)
    }

    fun wipe() {
        synchronized(sendLock) {
            synchronized(recvLock) {
                wiped = true
                sendKeyBytes.fill(0)
                recvKeyBytes.fill(0)
                sidBytes.fill(0)
            }
        }
    }

    private fun sealFrame(
        keyBytes: ByteArray,
        dirBytes: ByteArray,
        seq: Long,
        plaintext: ByteArray
    ): ByteArray {
        val nonce = buildNonce(dirBytes, seq)
        val aad = buildAad(seq)
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(
            Cipher.ENCRYPT_MODE,
            SecretKeySpec(keyBytes, "AES"),
            GCMParameterSpec(GCM_TAG_BITS, nonce)
        )
        cipher.updateAAD(aad)
        val ciphertext = cipher.doFinal(plaintext)

        return ByteArray(SEQ_SIZE + ciphertext.size).apply {
            ByteBuffer.wrap(this, 0, SEQ_SIZE).order(ByteOrder.BIG_ENDIAN).putLong(seq)
            System.arraycopy(ciphertext, 0, this, SEQ_SIZE, ciphertext.size)
        }
    }

    private fun openFrame(
        keyBytes: ByteArray,
        dirBytes: ByteArray,
        seq: Long,
        frame: ByteArray
    ): ByteArray {
        val nonce = buildNonce(dirBytes, seq)
        val aad = buildAad(seq)
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(
            Cipher.DECRYPT_MODE,
            SecretKeySpec(keyBytes, "AES"),
            GCMParameterSpec(GCM_TAG_BITS, nonce)
        )
        cipher.updateAAD(aad)
        return cipher.doFinal(frame, SEQ_SIZE, frame.size - SEQ_SIZE)
    }

    private fun buildNonce(dirBytes: ByteArray, seq: Long): ByteArray =
        ByteBuffer.allocate(NONCE_SIZE).order(ByteOrder.BIG_ENDIAN).apply {
            put(dirBytes)
            putLong(seq)
        }.array()

    private fun buildAad(seq: Long): ByteArray =
        ByteBuffer.allocate(sidBytes.size + SEQ_SIZE).order(ByteOrder.BIG_ENDIAN).apply {
            put(sidBytes)
            putLong(seq)
        }.array()

    private fun readBigEndianLong(frame: ByteArray): Long =
        ByteBuffer.wrap(frame, 0, SEQ_SIZE).order(ByteOrder.BIG_ENDIAN).long
}
