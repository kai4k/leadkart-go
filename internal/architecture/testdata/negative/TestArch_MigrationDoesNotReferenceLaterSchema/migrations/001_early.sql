CREATE SCHEMA IF NOT EXISTS early;
CREATE TABLE early.t (id int REFERENCES late.u(id));
