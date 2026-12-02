-- Routes of different sports over the same ground (a loop both walked and run), rebuilt by every route detection; one row each way.
-- Routes stay per sport, so times are only compared within one.
CREATE TABLE route_links (
  route_id INTEGER NOT NULL REFERENCES routes (id) ON DELETE CASCADE,
  linked_route_id INTEGER NOT NULL REFERENCES routes (id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users (id),
  PRIMARY KEY (route_id, linked_route_id)
);

CREATE INDEX idx_route_links_user_id ON route_links (user_id);
