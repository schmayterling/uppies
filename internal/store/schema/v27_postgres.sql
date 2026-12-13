create table if not exists oidc_identities (
	identity_hash text collate "C" primary key check (length(identity_hash) = 64),
	issuer_hash text collate "C" not null check (length(issuer_hash) = 64),
	issuer text collate "C" not null check (length(issuer) between 1 and 2048),
	subject text collate "C" not null check (length(subject) between 1 and 255),
	user_id bigint not null references users(id) on delete cascade,
	email text collate "C" not null default '' check (length(email) <= 320),
	linked_at_ms bigint not null,
	unique (user_id, issuer_hash)
);

create table if not exists oidc_transactions (
	state_hash text collate "C" primary key check (length(state_hash) = 64),
	nonce text collate "C" not null check (length(nonce) between 1 and 128),
	verifier text collate "C" not null check (length(verifier) between 43 and 128),
	user_id bigint references users(id) on delete cascade,
	return_to text collate "C" not null check (length(return_to) between 1 and 2048),
	expires_at_ms bigint not null
);

create index if not exists oidc_transactions_expires on oidc_transactions(expires_at_ms);
