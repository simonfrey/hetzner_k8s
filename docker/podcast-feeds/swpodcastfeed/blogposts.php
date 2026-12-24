<?php
// Links podcast episodes to their English book review posts on simon-frey.com/blog.
// blogposts.json is generated when the reviews are published: one entry per episode
// with the episode guid, the post URL, its title, verdict and newsletter drip date.

function loadBlogPosts() {
    $path = __DIR__ . '/blogposts.json';
    if (!is_file($path)) {
        return [];
    }
    $data = json_decode(file_get_contents($path), true);
    return is_array($data) ? $data : [];
}

function blogPostsByGuid($posts) {
    $map = [];
    foreach ($posts as $p) {
        $map[$p['guid']] = $p;
    }
    return $map;
}

// Point an <item> (as XML text) at its review: <link> becomes the post URL and the
// description and itunes:summary start with a link to it. BestOf replays carry the
// original guid plus "-replay-<date>", so they get the link of their source episode.
function addBlogLinkToItem($item, $postsByGuid) {
    if (!preg_match('/<guid[^>]*>(.*?)<\/guid>/s', $item, $m)) {
        return $item;
    }
    $guid = preg_replace('/-replay-\d{4}-\d{2}-\d{2}$/', '', trim($m[1]));
    if (!isset($postsByGuid[$guid])) {
        return $item;
    }
    $url = htmlspecialchars($postsByGuid[$guid]['url'], ENT_QUOTES | ENT_XML1);
    $html = '<p>Book review on the blog (English): <a href="' . $url . '">' . $url . '</a></p>';

    if (preg_match('/<link>.*?<\/link>/s', $item)) {
        $item = preg_replace('/<link>.*?<\/link>/s', '<link>' . $url . '</link>', $item, 1);
    } else {
        $item = str_replace('</guid>', '</guid><link>' . $url . '</link>', $item);
    }
    // The raw backup keeps descriptions as CDATA; index.php re-serializes items with
    // SimpleXML (LIBXML_NOCDATA), which turns them into escaped text. Handle both.
    foreach (['description', 'itunes:summary'] as $tag) {
        $open = '<' . $tag . '>';
        if (strpos($item, $open . '<![CDATA[') !== false) {
            $item = preg_replace('/' . preg_quote($open . '<![CDATA[', '/') . '/', addcslashes($open . '<![CDATA[' . $html, '\\$'), $item, 1);
        } elseif (strpos($item, $open) !== false) {
            $item = preg_replace('/' . preg_quote($open, '/') . '/', addcslashes($open . htmlspecialchars($html, ENT_QUOTES | ENT_XML1), '\\$'), $item, 1);
        }
    }
    return $item;
}

function addBlogLinksToFeed($feedContent, $postsByGuid) {
    return preg_replace_callback('/<item>.*?<\/item>/s', function ($m) use ($postsByGuid) {
        return addBlogLinkToItem($m[0], $postsByGuid);
    }, $feedContent);
}
