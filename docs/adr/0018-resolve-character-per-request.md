# Resolve each Character inside the authenticated Account

Plugin credentials identify an Account and Linked device, while every
Portfolio request explicitly selects a Character inside that Account.
Several RuneLite windows share an installation's credentials and may play
different Characters concurrently, so binding a mutable current Character to
the credential or device would let one window redirect another's requests.
Queued observations retain their original Character independently of the
current Game session, allowing delayed delivery without moving trading records
between Portfolios.
