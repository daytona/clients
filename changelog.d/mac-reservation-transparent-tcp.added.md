**Transparent TCP on reserved Macs** — Check `software.features` for
`outbound_proxy_transparent_tcp` before requesting it. Python and
TypeScript recognize that name and Go exposes
`MacReservationFeatureOutboundProxyTransparentTCP`. The CLI shows the name
in `reservation get`. This indicates support, not a free sandbox slot.
