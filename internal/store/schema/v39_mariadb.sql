create table if not exists oidc_identities (
	identity_hash char(64) not null primary key,
	issuer_hash char(64) not null,
	issuer varchar(2048) not null,
	subject varchar(255) not null,
	user_id bigint not null,
	email varchar(320) not null default '',
	linked_at_ms bigint not null,
	unique key oidc_identity_user_issuer (user_id, issuer_hash),
	constraint oidc_identity_user foreign key (user_id) references users(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;

create table if not exists oidc_transactions (
	state_hash char(64) not null primary key,
	nonce varchar(128) not null,
	verifier varchar(128) not null,
	user_id bigint null,
	return_to text not null,
	expires_at_ms bigint not null,
	key oidc_transactions_expires (expires_at_ms),
	constraint oidc_transaction_user foreign key (user_id) references users(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;
