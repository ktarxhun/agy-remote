package app.agyremote.android.crypto

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

class E2eeInteropTest {

    private fun loadVectorsJson() = run {
        val candidates = listOf(
            File("../protocol/vectors.json"),
            File("../../protocol/vectors.json"),
            File("protocol/vectors.json")
        )
        val file = candidates.firstOrNull { it.isFile }
            ?: error("Could not locate protocol/vectors.json from ${File(".").absolutePath}")
        Json.parseToJsonElement(file.readText()).jsonObject
    }

    private fun String.hexToBytes(): ByteArray {
        require(length % 2 == 0) { "Odd hex length: $length" }
        return ByteArray(length / 2) { i ->
            substring(i * 2, i * 2 + 2).toInt(16).toByte()
        }
    }

    private fun ByteArray.toHex(): String = joinToString("") { "%02x".format(it) }

    @Test
    fun matchesGoProtocolVectorsByteForByte() {
        val root = loadVectorsJson()
        val keys = root.getValue("keys").jsonObject
        val pairing = root.getValue("pairing").jsonObject
        val handshake = root.getValue("handshake").jsonObject
        val frames = root.getValue("frames").jsonObject
        val subkey = root.getValue("subkey").jsonObject

        val sStaticPriv = keys.getValue("server_static_priv").jsonPrimitive.content.hexToBytes()
        val sStaticPub = keys.getValue("server_static_pub").jsonPrimitive.content.hexToBytes()
        val sEphPub = keys.getValue("server_eph_pub").jsonPrimitive.content.hexToBytes()
        val cStaticPriv = keys.getValue("client_static_priv").jsonPrimitive.content.hexToBytes()
        val cEphPriv = keys.getValue("client_eph_priv").jsonPrimitive.content.hexToBytes()
        val cEphPub = keys.getValue("client_eph_pub").jsonPrimitive.content.hexToBytes()

        val deviceId = handshake.getValue("device_id").jsonPrimitive.content
        val challenge = handshake.getValue("challenge").jsonPrimitive.content.hexToBytes()
        val expectedKC2s = handshake.getValue("k_c2s").jsonPrimitive.content
        val expectedKS2c = handshake.getValue("k_s2c").jsonPrimitive.content
        val expectedKTag = handshake.getValue("k_tag").jsonPrimitive.content
        val expectedHandshakeTag = handshake.getValue("handshake_tag").jsonPrimitive.content

        val sessionKeys = E2eeEngine.deriveClientSession(
            cStaticPriv = cStaticPriv,
            cEphPriv = cEphPriv,
            sStaticPub = sStaticPub,
            sEphPub = sEphPub,
            challenge = challenge
        )
        assertEquals(expectedKC2s, sessionKeys.clientToServer.toHex())
        assertEquals(expectedKS2c, sessionKeys.serverToClient.toHex())
        assertEquals(expectedKTag, sessionKeys.tagKey.toHex())

        val tag = E2eeEngine.computeHandshakeTag(
            tagKey = sessionKeys.tagKey,
            deviceId = deviceId,
            cEphPub = cEphPub,
            sEphPub = sEphPub,
            challenge = challenge
        )
        assertEquals(expectedHandshakeTag, tag.toHex())
        assertTrue(
            E2eeEngine.verifyHandshakeTag(
                tagKey = sessionKeys.tagKey,
                deviceId = deviceId,
                cEphPub = cEphPub,
                sEphPub = sEphPub,
                challenge = challenge,
                tag = tag
            )
        )

        val flippedChallenge = challenge.copyOf().also { it[0] = (it[0].toInt() xor 0x01).toByte() }
        assertFalse(
            E2eeEngine.verifyHandshakeTag(
                tagKey = sessionKeys.tagKey,
                deviceId = deviceId,
                cEphPub = cEphPub,
                sEphPub = sEphPub,
                challenge = flippedChallenge,
                tag = tag
            )
        )

        val flippedSEph = sEphPub.copyOf().also { it[31] = (it[31].toInt() xor 0x01).toByte() }
        assertFalse(
            E2eeEngine.verifyHandshakeTag(
                tagKey = sessionKeys.tagKey,
                deviceId = deviceId,
                cEphPub = cEphPub,
                sEphPub = flippedSEph,
                challenge = challenge,
                tag = tag
            )
        )

        val pairToken = pairing.getValue("pair_token").jsonPrimitive.content.hexToBytes()
        val pairEphPriv = pairing.getValue("pair_eph_priv").jsonPrimitive.content.hexToBytes()
        val pairNonce = pairing.getValue("pair_nonce").jsonPrimitive.content.hexToBytes()
        val pairPlaintext = pairing.getValue("plaintext_utf8").jsonPrimitive.content.encodeToByteArray()
        val expectedEnvelope = pairing.getValue("envelope").jsonPrimitive.content

        val envelope = E2eeEngine.sealPairing(
            serverPub = sStaticPub,
            pairToken = pairToken,
            plaintext = pairPlaintext,
            fixedEphPriv = pairEphPriv,
            fixedNonce = pairNonce
        )
        assertEquals(expectedEnvelope, envelope.toHex())
        val openedPairing = E2eeEngine.openPairing(
            recipientPriv = sStaticPriv,
            pairToken = pairToken,
            envelope = envelope
        )
        assertArrayEquals(pairPlaintext, openedPairing)

        val sid = frames.getValue("sid").jsonPrimitive.content
        val c2sSeq0Pt = frames.getValue("c2s_seq0_plaintext_utf8").jsonPrimitive.content.encodeToByteArray()
        val expectedC2sSeq0Frame = frames.getValue("c2s_seq0_frame").jsonPrimitive.content
        val c2sSeq1Pt = frames.getValue("c2s_seq1_plaintext_utf8").jsonPrimitive.content.encodeToByteArray()
        val expectedC2sSeq1Frame = frames.getValue("c2s_seq1_frame").jsonPrimitive.content
        val s2cSeq1Pt = frames.getValue("s2c_seq1_plaintext_utf8").jsonPrimitive.content.encodeToByteArray()
        val s2cSeq1Frame = frames.getValue("s2c_seq1_frame").jsonPrimitive.content.hexToBytes()

        val clientCipher = FrameCipher(
            sid = sid,
            sendKey = sessionKeys.clientToServer,
            recvKey = sessionKeys.serverToClient
        )
        val c2sSeq0Frame = clientCipher.encryptWithSeq(0L, c2sSeq0Pt)
        assertEquals(expectedC2sSeq0Frame, c2sSeq0Frame.toHex())

        val c2sSeq1Frame = clientCipher.encrypt(c2sSeq1Pt)
        assertEquals(expectedC2sSeq1Frame, c2sSeq1Frame.toHex())

        val decryptedS2cSeq1 = clientCipher.decrypt(s2cSeq1Frame)
        assertArrayEquals(s2cSeq1Pt, decryptedS2cSeq1)

        val serverCipher = FrameCipher(
            sid = sid,
            sendKey = sessionKeys.serverToClient,
            recvKey = sessionKeys.clientToServer,
            sendDir = FrameCipher.DIR_S2C,
            recvDir = FrameCipher.DIR_C2S
        )
        assertArrayEquals(c2sSeq0Pt, serverCipher.decryptWithSeq(0L, c2sSeq0Frame))
        assertArrayEquals(c2sSeq1Pt, serverCipher.decrypt(c2sSeq1Frame))

        val subkeyRoot = subkey.getValue("root_key").jsonPrimitive.content.hexToBytes()
        val subkeyInfo = subkey.getValue("info").jsonPrimitive.content
        val expectedDerivedSubkey = subkey.getValue("derived_key").jsonPrimitive.content
        val actualDerivedSubkey = E2eeEngine.deriveSubkey(subkeyRoot, subkeyInfo)
        assertEquals(expectedDerivedSubkey, actualDerivedSubkey.toHex())

        assertThrows(IllegalArgumentException::class.java) {
            E2eeEngine.deriveSubkey(subkeyRoot, "")
        }

        sessionKeys.wipe()
        assertTrue(sessionKeys.clientToServer.all { it == 0.toByte() })
        assertTrue(sessionKeys.serverToClient.all { it == 0.toByte() })
        assertTrue(sessionKeys.tagKey.all { it == 0.toByte() })

        clientCipher.wipe()
        assertThrows(IllegalStateException::class.java) {
            clientCipher.encrypt(byteArrayOf(1, 2, 3))
        }
        assertThrows(IllegalStateException::class.java) {
            clientCipher.decrypt(s2cSeq1Frame)
        }
    }

    @Test
    fun frameCipherRejectsReplayAndOutOfOrderSeq() {
        val kC2s = ByteArray(32) { (it + 1).toByte() }
        val kS2c = ByteArray(32) { (it + 33).toByte() }
        val sid = "ws-replay-test"

        val clientCipher = FrameCipher(sid = sid, sendKey = kC2s, recvKey = kS2c)
        val serverCipher = FrameCipher(
            sid = sid,
            sendKey = kS2c,
            recvKey = kC2s,
            sendDir = FrameCipher.DIR_S2C,
            recvDir = FrameCipher.DIR_C2S
        )

        val seq0 = serverCipher.encryptWithSeq(0L, "zero".encodeToByteArray())
        val seq1 = serverCipher.encrypt("one".encodeToByteArray())
        val seq2 = serverCipher.encrypt("two".encodeToByteArray())
        val seq3 = serverCipher.encrypt("three".encodeToByteArray())

        // seq == 0 must be rejected by stream decrypt()
        assertThrows(IllegalArgumentException::class.java) {
            clientCipher.decrypt(seq0)
        }

        // seq 1 succeeds
        assertEquals("one", clientCipher.decrypt(seq1).decodeToString())

        // Replay seq 1 fails
        assertThrows(IllegalArgumentException::class.java) {
            clientCipher.decrypt(seq1)
        }

        // Out-of-order seq 3 while expecting seq 2 fails without advancing expectedRecvSeq
        assertThrows(IllegalArgumentException::class.java) {
            clientCipher.decrypt(seq3)
        }

        // Tampered ciphertext/tag at expected seq 2 fails without advancing expectedRecvSeq
        val tamperedSeq2 = seq2.copyOf().also { it[it.lastIndex] = (it[it.lastIndex].toInt() xor 0xFF).toByte() }
        assertThrows(javax.crypto.AEADBadTagException::class.java) {
            clientCipher.decrypt(tamperedSeq2)
        }

        // seq 2 still succeeds cleanly, followed by seq 3
        assertEquals("two", clientCipher.decrypt(seq2).decodeToString())
        assertEquals("three", clientCipher.decrypt(seq3).decodeToString())
    }

    @Test
    fun generateKeyPairProducesValid32ByteKeys() {
        val kpA = E2eeEngine.generateKeyPair()
        val kpB = E2eeEngine.generateKeyPair()
        assertEquals(32, kpA.privateKey.size)
        assertEquals(32, kpA.publicKey.size)
        assertEquals(32, kpB.privateKey.size)
        assertEquals(32, kpB.publicKey.size)
        assertFalse(kpA.publicKey.contentEquals(kpB.publicKey))

        val challenge = ByteArray(32) { 0x5A }
        val sessA = E2eeEngine.deriveClientSession(
            cStaticPriv = kpA.privateKey,
            cEphPriv = kpB.privateKey,
            sStaticPub = kpB.publicKey,
            sEphPub = kpA.publicKey,
            challenge = challenge
        )
        assertEquals(32, sessA.clientToServer.size)
        assertEquals(32, sessA.serverToClient.size)
        assertEquals(32, sessA.tagKey.size)
    }
}
