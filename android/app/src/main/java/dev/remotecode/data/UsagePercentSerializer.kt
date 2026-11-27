package dev.remotecode.data

import kotlinx.serialization.KSerializer
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.JsonDecoder
import kotlin.math.roundToInt

/** Providers can return fractional usage. The UI and stored model use whole percentages. */
internal object UsagePercentSerializer : KSerializer<Int> {
    override val descriptor = PrimitiveSerialDescriptor("dev.remotecode.data.UsagePercent", PrimitiveKind.INT)

    override fun deserialize(decoder: Decoder): Int =
        if (decoder is JsonDecoder) decoder.decodeDouble().roundToInt() else decoder.decodeInt()

    override fun serialize(encoder: Encoder, value: Int) = encoder.encodeInt(value)
}
