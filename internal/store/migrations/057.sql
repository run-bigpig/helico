CREATE TABLE git_favorites (
     repository TEXT NOT NULL, ref TEXT NOT NULL, favorite INTEGER NOT NULL,
     PRIMARY KEY (repository, ref)
   );
