package relay

// Login lets Git in at one host, and is offered to no other. The zero Login says
// that git-relay has none for a host; one without a Token, that it has none for
// this repository.
type Login struct{ Host, User, Token string }
