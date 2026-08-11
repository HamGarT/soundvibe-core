CREATE TABLE listening_share_exceptions (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    friend_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    excluded BOOLEAN NOT NULL,
    -- true  = excluir a friend_id cuando share_default = 'all_friends'
    -- false = incluir a friend_id cuando share_default = 'selected_only'
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, friend_id),
    CHECK (user_id != friend_id)
);
