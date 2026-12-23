-- +goose Up
CREATE TABLE public.built (at timestamptz NOT NULL);
INSERT INTO public.built VALUES (clock_timestamp());
