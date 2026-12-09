package app.agyremote.android.auth

import android.content.Context
import androidx.credentials.CreatePublicKeyCredentialRequest
import androidx.credentials.CreatePublicKeyCredentialResponse
import androidx.credentials.CredentialManager
import androidx.credentials.GetCredentialRequest
import androidx.credentials.GetPublicKeyCredentialOption
import androidx.credentials.PublicKeyCredential

interface PasskeyAuthenticator {
    suspend fun createPasskey(activity: Context, creationOptionsJson: String): String
    suspend fun getPasskey(activity: Context, requestOptionsJson: String): String
}

class PasskeyManager(
    private val credentialManager: CredentialManager
) : PasskeyAuthenticator {

    constructor(context: Context) : this(CredentialManager.create(context))

    override suspend fun createPasskey(activity: Context, creationOptionsJson: String): String {
        val request = CreatePublicKeyCredentialRequest(requestJson = creationOptionsJson)
        val result = credentialManager.createCredential(activity, request)
        val response = result as? CreatePublicKeyCredentialResponse
            ?: error("Beklenmeyen passkey kayıt yanıtı türü: ${result::class.java.name}")
        return response.registrationResponseJson
    }

    override suspend fun getPasskey(activity: Context, requestOptionsJson: String): String {
        val option = GetPublicKeyCredentialOption(requestJson = requestOptionsJson)
        val request = GetCredentialRequest(listOf(option))
        val result = credentialManager.getCredential(activity, request)
        val credential = result.credential as? PublicKeyCredential
            ?: error("Beklenmeyen passkey doğrulama yanıtı türü: ${result.credential::class.java.name}")
        return credential.authenticationResponseJson
    }
}
