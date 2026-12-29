**Check whether a reserved Mac supports transparent TCP.** When the API
reports `outbound_proxy_transparent_tcp` in `software.features`, Python and
TypeScript recognize that name and Go exposes
`MacReservationFeatureOutboundProxyTransparentTCP`. The CLI shows the name
in `reservation get`. This indicates support, not a free sandbox slot.
